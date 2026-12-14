package setup

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/menu"
)

const otherServer = "http://127.0.0.1:8799"

// firstKB stands, in fakeAny's events, for the first knowledge base asked.
const firstKB = "<first>"

// fakeAny is AskAny: it reports its events, then answers when released,
// recording the sources of each question.
type fakeAny struct {
	mu      sync.Mutex
	gate    chan struct{}
	asked   []string
	sources []ask.Sources
	events  []ask.Event
	answer  string
	origins map[string]string
	err     error
}

func (f *fakeAny) AskAny(ctx context.Context, src ask.Sources, q string, h []ask.Exchange, progress func(ask.Event)) (ask.Answer, error) {
	f.mu.Lock()
	f.asked, f.sources = append(f.asked, q), append(f.sources, src)
	gate, err, events := f.gate, f.err, f.events
	f.mu.Unlock()
	for _, e := range events {
		if e.Source == firstKB { // a search goes to a knowledge base asked, as claude's would
			if len(src.KBs) == 0 {
				continue
			}
			e.Source = src.KBs[0].Key
		}
		progress(e)
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ask.Answer{}, ask.ErrStopped
		}
	}
	if err != nil {
		return ask.Answer{}, err
	}
	return ask.Answer{Text: f.answer, Turns: 2, Took: 3 * time.Second, Origins: f.origins, Cost: 0.01, CostKnown: true,
		Titles: map[string]string{"memo://doc/1": "Work guide"}}, nil
}

func (f *fakeAny) last() ask.Sources {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sources[len(f.sources)-1]
}

// amaHarness has two running servers, work and home, and one that is
// stopped.
func amaHarness(t *testing.T) (*harness, *fakeAny) {
	t.Helper()
	h, _ := askHarness(t)
	h.servers = map[string]menu.ServerView{
		connectServer: {Key: connectServer, KB: "work", URL: connectServer, Auth: "token", TokenFile: "/tok", State: menu.Running},
		otherServer:   {Key: otherServer, KB: "home", URL: otherServer, State: menu.Running},
		"kb:old":      {Key: "kb:old", KB: "old", State: menu.Stopped},
	}
	h.s.d.Servers = func() []menu.ServerView {
		var out []menu.ServerView
		for _, v := range h.servers {
			out = append(out, v)
		}
		return out
	}
	f := &fakeAny{
		answer:  "From work: memo://doc/1. From home: memo://doc/2. See [the RFC](https://www.rfc-editor.org/rfc/rfc9110.html).",
		origins: map[string]string{"memo://doc/1": connectServer, "memo://doc/2": otherServer},
		events: []ask.Event{
			{Tool: "search", Detail: "ttl", Source: firstKB},
			{Tool: "WebSearch", Detail: "http ttl", Source: ask.WebSource},
		},
	}
	h.s.d.AskAny = f.AskAny
	return h, f
}

func TestAMAPicksSources(t *testing.T) {
	h, f := amaHarness(t)
	body := h.enter("/ama")
	// A new conversation offers the running knowledge bases, none picked,
	// and the web, not picked; a stopped server is not offered.
	lacks(t, "empty page", body, "Ask me anything", `name="kb" value="`+connectServer+`"> work`, `name="kb" value="`+otherServer+`"> home`,
		`name="web" value="1"> The web`, "Nothing picked: the model answers alone.", `name="starter" value="What do my knowledge bases hold, in a few lines each?"`)
	if strings.Contains(body, "kb:old") || strings.Contains(body, "<script") {
		t.Errorf("empty page:\n%s", body)
	}

	// The question goes to the sources picked: home and the web.
	body = h.follow("/ama", url.Values{"question": {"What TTL?"}, "kb": {otherServer, "kb:old"}, "web": {"1"}}).rest()
	src := f.last()
	if len(src.KBs) != 1 || src.KBs[0].Key != otherServer || src.KBs[0].Label != "home" || src.KBs[0].Server.URL != otherServer || !src.Web {
		t.Errorf("sources = %+v", src)
	}
	lacks(t, "answered page", body, "From home and the web",
		`Searching home for <q class="what">ttl</q>`, `Searching the web for <q class="what">http ttl</q>`,
		// Each memory links to the server it came from; the web page is a source too.
		`href="/ask/open?server=`+url.QueryEscape(connectServer)+`&amp;uri=memo%3A%2F%2Fdoc%2F1"`,
		`href="/ask/open?server=`+url.QueryEscape(otherServer)+`&amp;uri=memo%3A%2F%2Fdoc%2F2"`,
		`<a href="https://www.rfc-editor.org/rfc/rfc9110.html" title="https://www.rfc-editor.org/rfc/rfc9110.html">rfc-editor.org/rfc/rfc9110.html</a>`,
		// The pick is remembered for the next question.
		`name="kb" value="`+otherServer+`" checked> home`, `name="kb" value="`+connectServer+`"> work`, `name="web" value="1" checked> The web`)

	// Nothing picked: the model answers alone.
	h.follow("/ama", url.Values{"question": {"Hi?"}}).rest()
	if src := f.last(); !src.None() {
		t.Errorf("model only: %+v", src)
	}
	// A starter goes to the sources picked with it.
	h.follow("/ama", url.Values{"starter": {amaStarters[0]}, "kb": {connectServer}}).rest()
	f.mu.Lock()
	q := f.asked[len(f.asked)-1]
	f.mu.Unlock()
	if src := f.last(); q != amaStarters[0] || len(src.KBs) != 1 || src.KBs[0].Key != connectServer || src.Web {
		t.Errorf("starter: %q to %+v", q, src)
	}
}

// Ask again goes to the sources the question went to, not those picked
// since; the record keeps the sources, and the pane lists the window's
// conversations only.
func TestAMARetryAndRecord(t *testing.T) {
	h, f := amaHarness(t)
	h.enter("/ama")
	h.follow("/ama", url.Values{"question": {"What TTL?"}, "kb": {connectServer}, "web": {"1"}}).rest()
	h.s.mu.Lock()
	h.s.conv(amaKey).pick = &amaPick{} // picked nothing since
	h.s.mu.Unlock()
	h.follow("/ama/retry", nil).rest()
	f.mu.Lock()
	n := len(f.sources)
	f.mu.Unlock()
	if src := f.last(); n != 2 || len(src.KBs) != 1 || src.KBs[0].Key != connectServer || !src.Web {
		t.Errorf("asked again of %+v (%d)", src, n)
	}
	entries, err := h.s.asklog.Entries()
	if err != nil || len(entries) != 2 {
		t.Fatalf("record: %v, %v", entries, err)
	}
	e := entries[1]
	if !e.AMA || e.Server != "" || e.KB != "" || !slices.Equal(e.Sources, []string{"work", "web"}) || e.Replaces != entries[0].ID ||
		e.Origins["memo://doc/2"] != otherServer || len(e.Steps) != 2 || e.Steps[0].Source != "work" || e.Steps[1].Source != ask.WebSource {
		t.Errorf("entry = %+v", e)
	}
	// The pane lists this conversation; the Ask window's does not.
	body := h.enter("/ama")
	lacks(t, "ama pane", body, `action="/ama/resume"`, `title="What TTL?"`)
	if body := h.enter(askPage()); strings.Contains(body, "What TTL?") {
		t.Errorf("the Ask pane lists an AMA conversation:\n%s", body)
	}

	// A new conversation picks nothing again; resuming the old one brings
	// back its answers, linked to where they came from, and its pick.
	h.post("/ama/clear", nil)
	body = h.enter("/ama")
	if strings.Contains(body, `class="q"`) || strings.Contains(body, "checked") {
		t.Errorf("cleared page:\n%s", body)
	}
	h.post("/ama/resume", url.Values{"conversation": {e.Conversation}})
	body = h.enter("/ama")
	lacks(t, "resumed page", body, `<div class="q">What TTL?</div>`, "From work and the web",
		`href="/ask/open?server=`+url.QueryEscape(otherServer)+`&amp;uri=memo%3A%2F%2Fdoc%2F2"`, `Searching work for`,
		`name="kb" value="`+connectServer+`" checked> work`, `name="web" value="1" checked>`)
}

// The history shows the window's questions with where they went, and can
// be narrowed to them.
func TestAMAHistory(t *testing.T) {
	h, _ := amaHarness(t)
	h.enter("/ama")
	h.follow("/ama", url.Values{"question": {"What TTL?"}, "kb": {connectServer}, "web": {"1"}}).rest()
	_, body := h.get(h.s.Origin() + "/ask/log?from=ama&kb=*ama")
	lacks(t, "history", body, "‹ Back to Ask Me Anything", `<option value="*ama" selected>Ask Me Anything</option>`, `<span class="kb">Ask Me Anything</span>`,
		"<dt>Sources</dt><dd>work and the web</dd>", `Searching work for <q class="what">ttl</q>`,
		`href="/ask/open?server=`+url.QueryEscape(otherServer)+`&amp;uri=memo%3A%2F%2Fdoc%2F2"`, `<input type="hidden" name="from" value="ama">`)
	if _, body := h.get(h.s.Origin() + "/ask/log?kb=work"); strings.Contains(body, "What TTL?") {
		t.Errorf("an AMA question shows under the knowledge base work:\n%s", body)
	}
}

func TestAMAStopAndErrors(t *testing.T) {
	h, f := amaHarness(t)
	f.gate = make(chan struct{})
	h.enter("/ama")
	page := h.follow("/ama", url.Values{"question": {"Slow?"}, "kb": {connectServer}})
	lacks(t, "live page", page.until("Searching work"), "Answering from work…", `action="/ama/stop"`)
	h.post("/ama/stop", nil)
	lacks(t, "stopped page", page.rest(), "Stopped before the answer was finished.", "Try again")

	f.mu.Lock()
	f.gate, f.err = nil, ask.ErrNotFound
	f.mu.Unlock()
	body := h.follow("/ama", url.Values{"question": {"Again?"}}).rest()
	lacks(t, "failed page", body, "<b>No answer.</b> Claude Code (claude) not found", "From the model alone")
	entries, _ := h.s.asklog.Entries()
	if len(entries) != 2 || entries[0].Outcome != asklog.Stopped || entries[1].Outcome != asklog.Failed || entries[1].Sources != nil {
		t.Errorf("record: %+v", entries)
	}
}

// The web may not work with every sign-in: the page says what to do.
func TestAMAWebNote(t *testing.T) {
	h, _ := amaHarness(t)
	cfg := h.cfg()
	cfg.Ask = &config.Ask{Auth: "bedrock"}
	if _, err := config.SaveIf(config.Path(h.home), cfg, config.Revision(config.Path(h.home))); err != nil {
		t.Fatal(err)
	}
	lacks(t, "page", h.enter("/ama"), "Web search may not be available when Claude Code signs in through Amazon Bedrock", "choose another sign-in in Ask settings")
}

// A failure says first what to do, for the sources the question went to.
func TestAMAErrorSaysWhatToDo(t *testing.T) {
	h, f := amaHarness(t)
	h.enter("/ama")
	f.mu.Lock()
	f.err = errors.New("claude: API Error: 400 web_search not supported")
	f.mu.Unlock()
	body := h.follow("/ama", url.Values{"question": {"News?"}, "web": {"1"}}).rest()
	lacks(t, "failed page", body, "<b>No answer.</b> Try again. If it fails again, untick the web: web search may not be available with the sign-in chosen in Ask settings. Claude Code said: claude: API Error: 400 web_search not supported")
	body = h.follow("/ama", url.Values{"question": {"KB?"}, "kb": {connectServer}}).rest()
	lacks(t, "failed page", body, "Check that the servers of the knowledge bases picked are running, then try again. Claude Code said:")
	if err := amaError(ask.ErrStopped, ask.Sources{Web: true}); err != ask.ErrStopped {
		t.Errorf("stopped: %v", err)
	}
}

func TestWebLinks(t *testing.T) {
	got := webLinks("See https://a.example/x. And [b](https://b.example/y?q=1), <https://a.example/x>, `http://c.example`, and http://.")
	want := []string{"https://a.example/x", "https://b.example/y?q=1", "http://c.example"}
	if !slices.Equal(got, want) {
		t.Errorf("webLinks = %q", got)
	}
	if got := webTitle("https://www.example.com/docs/"); got != "example.com/docs" {
		t.Errorf("webTitle = %q", got)
	}
}

func TestAMAPickDescribe(t *testing.T) {
	for _, c := range []struct {
		p    amaPick
		want string
	}{
		{amaPick{}, "the model alone"},
		{amaPick{Web: true}, "the web"},
		{amaPick{Labels: []string{"a"}}, "a"},
		{amaPick{Labels: []string{"a", "b"}, Web: true}, "a, b and the web"},
	} {
		if got := c.p.Describe(); got != c.want {
			t.Errorf("%+v: %q", c.p, got)
		}
	}
}
