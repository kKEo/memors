package setup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/menu"
)

// fakeAsker reports its events, then answers when released (or says it was
// stopped), recording what it was asked.
type fakeAsker struct {
	mu      sync.Mutex
	gate    chan struct{}
	asked   []string
	servers []ask.Server
	history [][]ask.Exchange
	events  []ask.Event
	answer  string
	err     error
	// What Summarize was asked: how, and of which exchanges.
	sums    []ask.Summary
	summed  [][]ask.Exchange
	summary string
}

func (f *fakeAsker) Summarize(ctx context.Context, sum ask.Summary, h []ask.Exchange, progress func(ask.Event)) (ask.Answer, error) {
	f.mu.Lock()
	f.sums, f.summed = append(f.sums, sum), append(f.summed, h)
	gate, err := f.gate, f.err
	f.mu.Unlock()
	progress(ask.Event{Text: "# Draft"})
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
	return ask.Answer{Text: f.summary, Turns: 1, Took: 2 * time.Second, Cost: 0.02, CostKnown: true, StopReason: "success", Model: "haiku"}, nil
}

func (f *fakeAsker) Ask(ctx context.Context, srv ask.Server, q string, h []ask.Exchange, progress func(ask.Event)) (ask.Answer, error) {
	f.mu.Lock()
	f.asked, f.servers, f.history = append(f.asked, q), append(f.servers, srv), append(f.history, h)
	gate, err := f.gate, f.err
	f.mu.Unlock()
	for _, e := range f.events {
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
	return ask.Answer{Text: f.answer, Turns: 3, Took: 4 * time.Second, Titles: map[string]string{"memo://doc/1": "The <big> answer"},
		Cost: 0.0125, CostKnown: true, Usage: ask.Usage{Input: 1200, Output: 340, CacheRead: 56000, Details: ask.OutputDetails{Thinking: 20}},
		Models: []string{"claude-test-1", "claude-test-2"}, PerModel: []ask.ModelUsage{
			{Model: "claude-test-1", Input: 1000, Output: 300, CacheRead: 56000, Cost: new(0.0100)},
			{Model: "claude-test-2", Input: 200, Output: 40, Cost: new(0.0025)},
		},
		APITook: 3500 * time.Millisecond, SessionID: "session-1", StopReason: "success",
		Model: "haiku", Effort: "low", MaxTurns: 12, Timeout: 180 * time.Second, MaxBudgetUSD: 0.5, Instructions: true}, nil
}

func askHarness(t *testing.T) (*harness, *fakeAsker) {
	t.Helper()
	h := newHarness(t)
	h.servers = map[string]menu.ServerView{connectServer: {Key: connectServer, KB: "work", URL: connectServer, Auth: "token", TokenFile: "/tok", State: menu.Running}}
	f := &fakeAsker{answer: "**Forty-two.**\n\nSee memo://doc/1 and memo://nowhere/9.", events: []ask.Event{{Text: "Let me <look>."}, {Tool: "search", Detail: "the <answer>"}, {Text: "Forty"}}}
	f.summary = "# The answer\n\nIt is forty-two (memo://doc/1)."
	h.s.d.Ask = f.Ask
	h.s.d.Summarize = f.Summarize
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }
	h.s.d.OpenMemo = func(server, path string) {
		h.mu.Lock()
		h.opened = append(h.opened, "memo:"+server+path)
		h.mu.Unlock()
	}
	return h, f
}

func askPage() string { return "/ask?" + url.Values{"server": {connectServer}}.Encode() }

func askForm(more ...string) url.Values {
	v := url.Values{"server": {connectServer}}
	for i := 0; i+1 < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return v
}

// following is an Ask page that is still arriving.
type following struct {
	t    *testing.T
	body io.ReadCloser
	got  string
}

// follow posts form to path and returns the page it lands on, unread.
func (h *harness) follow(path string, form url.Values) *following {
	h.t.Helper()
	resp, err := h.c.PostForm(h.s.Origin()+path, form)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { resp.Body.Close() })
	return &following{t: h.t, body: resp.Body}
}

// until reads on to want, and returns the page so far.
func (f *following) until(want string) string {
	f.t.Helper()
	buf := make([]byte, 4096)
	for !strings.Contains(f.got, want) {
		n, err := f.body.Read(buf)
		f.got += string(buf[:n])
		if err != nil {
			if !strings.Contains(f.got, want) {
				f.t.Fatalf("the page never showed %q (%v):\n%s", want, err, f.got)
			}
			break
		}
	}
	return f.got
}

// rest reads the page to its end.
func (f *following) rest() string {
	f.t.Helper()
	b, _ := io.ReadAll(f.body)
	f.got += string(b)
	return f.got
}

func lacks(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, body)
		}
	}
}

func TestAskConversation(t *testing.T) {
	h, f := askHarness(t)
	f.gate = make(chan struct{})
	body := h.enter(askPage())
	lacks(t, "empty page", body, "Ask <b>work</b>", `name="question"`, "only this server's MCP attached", `value="What is this knowledge base about?"`, "Ask about work…")
	if strings.Contains(body, `http-equiv="refresh"`) || strings.Contains(body, "/ask/stop") || strings.Contains(body, "<script") {
		t.Errorf("empty page:\n%s", body)
	}
	// Asking shows the question at once, then what claude does as it does
	// it: the page keeps arriving until the answer is in.
	page := h.follow("/ask", askForm("question", "  What is the <answer>?  "))
	body = page.until("Forty")
	lacks(t, "page in the making", body, `<div class="q">What is the &lt;answer&gt;?</div>`, `action="/ask/stop"`, "Asking Claude Code",
		`<div class="step"><span>Searching for <q class="what">the &lt;answer&gt;</q></span></div>`, `<div class="draft">Let me &lt;look&gt;.</div>`, `<div class="draft">Forty`)
	if strings.Contains(body, `name="question"`) {
		t.Error("the question box shows while a question runs")
	}
	// A second question meanwhile is ignored; a window opened meanwhile
	// sees the same turn from its start.
	h.follow("/ask", askForm("question", "and this?")).until("Searching for")
	close(f.gate)
	body = page.rest()
	f.mu.Lock()
	if len(f.asked) != 1 || f.asked[0] != "What is the <answer>?" || f.servers[0] != (ask.Server{URL: connectServer, Auth: "token", TokenFile: "/tok", DefaultTokenFile: h.home + "/http-token"}) {
		t.Errorf("asked %q of %+v", f.asked, f.servers)
	}
	f.gate = nil
	f.mu.Unlock()
	open := `href="/ask/open?server=` + url.QueryEscape(connectServer) + `&amp;uri=memo%3A%2F%2Fdoc%2F1"`
	lacks(t, "answered page", body, `Forty</div>`+"\n"+`<i class="end"></i></div>`, "<p><strong>Forty-two.</strong></p>", `<a `+open+`>memo://doc/1</a>`, "memo://nowhere/9.",
		open+` title="memo://doc/1 · open in the knowledge base window">The &lt;big&gt; answer</a>`, "4s · 3 steps", "Ask a follow-up…", "Copy answer", "Ask again", "New conversation", `name="question"`, "</body></html>")
	if strings.Count(body, "</article>") != 1 || strings.Contains(body, "nowhere%2F9") {
		t.Errorf("answered page:\n%s", body)
	}
	// The page read afresh shows the same exchange, its steps folded away.
	_, body = h.get(h.s.Origin() + askPage())
	lacks(t, "page read afresh", body, `<article class="turn" id="t1">`, "<summary>1 lookup in the knowledge base</summary>", `Searching for <q class="what">the &lt;answer&gt;</q>`, "<p><strong>Forty-two.</strong></p>", "Ask again")
	if strings.Contains(body, "/ask/stop") || strings.Contains(body, `class="draft"`) {
		t.Errorf("page read afresh:\n%s", body)
	}
	// A follow-up gets the earlier exchange as context.
	body = h.follow("/ask", askForm("question", "Why?")).rest()
	lacks(t, "follow-up", body, `id="t1"`, `<div class="q">Why?</div>`)
	f.mu.Lock()
	if len(f.history) != 2 || len(f.history[1]) != 1 || f.history[1][0].Question != "What is the <answer>?" || !strings.HasPrefix(f.history[1][0].Answer, "**Forty-two.**") {
		t.Errorf("follow-up context = %+v", f.history)
	}
	f.mu.Unlock()
	if strings.Count(body, "Ask again") != 1 {
		t.Error("only the newest answer can be asked again")
	}
	// Copy puts the answer, as written, on the clipboard.
	_, body = h.post("/ask/copy", askForm("n", "1"))
	if len(h.copied) != 1 || h.copied[0] != "**Forty-two.**\n\nSee memo://doc/1 and memo://nowhere/9." || strings.Count(body, "Copied ✓") != 1 {
		t.Errorf("copied %q", h.copied)
	}
	// A cited memory opens in the server's window; the page stays.
	for _, uri := range []string{"memo://doc/1", "memo://doc/../live", "http://elsewhere/"} {
		code, _ := h.get(h.s.Origin() + "/ask/open?" + url.Values{"server": {connectServer}, "uri": {uri}}.Encode())
		if code != http.StatusNoContent || len(h.opened) != 1 {
			t.Errorf("open %s: %d, opened %q", uri, code, h.opened)
		}
	}
	if h.opened[0] != "memo:"+connectServer+"/doc/1" {
		t.Errorf("opened %q", h.opened)
	}
	// Clear forgets it all.
	_, body = h.post("/ask/clear", askForm())
	if strings.Contains(body, "Forty-two") || !strings.Contains(body, "Ask about work…") {
		t.Errorf("after clear:\n%s", body)
	}
}

func TestAskStopAndRetry(t *testing.T) {
	h, f := askHarness(t)
	f.gate = make(chan struct{})
	h.enter(askPage())
	// Stop ends the question; what there was of the answer stays, and is
	// no context for the next one.
	page := h.follow("/ask", askForm("question", "Slow one?"))
	page.until("Forty")
	_, body := h.post("/ask/stop", askForm())
	lacks(t, "stopped page", body, `<div class="q">Slow one?</div>`, "<p>Forty</p>", "Stopped before the answer was finished.", "Try again", `name="question"`, "1 lookup in the knowledge base")
	if strings.Contains(body, "Ask again") || strings.Contains(body, "steps</span>") {
		t.Errorf("stopped page:\n%s", body)
	}
	lacks(t, "the page that was following", page.rest(), "Stopped before the answer was finished.", "</body></html>")
	// Try again asks the same question, in place of the stopped one.
	f.mu.Lock()
	f.gate = nil
	f.mu.Unlock()
	body = h.follow("/ask/retry", askForm()).rest()
	lacks(t, "retried page", body, "<p><strong>Forty-two.</strong></p>", "Ask again")
	f.mu.Lock()
	if len(f.asked) != 2 || f.asked[1] != "Slow one?" || len(f.history[1]) != 0 {
		t.Errorf("asked %q with %+v", f.asked, f.history)
	}
	f.mu.Unlock()
	if strings.Count(body, `<div class="q">`) != 1 || strings.Contains(body, "Stopped before") {
		t.Errorf("the stopped exchange is still there:\n%s", body)
	}
	// Clearing stops a question too.
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
	page = h.follow("/ask", askForm("question", "Another?"))
	page.until("Forty")
	h.post("/ask/clear", askForm())
	page.rest()
	_, body = h.get(h.s.Origin() + askPage())
	if strings.Contains(body, "Another?") || strings.Contains(body, "/ask/stop") {
		t.Errorf("after clearing a running question:\n%s", body)
	}
}

// The conversation is written up from a popup: as a compact summary or as
// an article, with what the reader asks of it.
func TestAskSummary(t *testing.T) {
	h, f := askHarness(t)
	body := h.enter(askPage())
	if strings.Contains(body, "/ask/summary") {
		t.Error("an empty conversation offers a summary")
	}
	// Nothing to write up: nothing happens.
	if _, body = h.post("/ask/summary", askForm("style", "article")); len(f.sums) != 0 || !strings.Contains(body, "Ask about work…") {
		t.Errorf("summarized nothing: %+v", f.sums)
	}
	body = h.follow("/ask", askForm("question", "What is the answer?")).rest()
	lacks(t, "the popup", body, `<details class="pop"><summary`, "Summarize…", `action="/ask/summary"`,
		`name="style" value="compact" checked`, `name="style" value="article"`, `name="details"`, "Purpose, target audience", ">Cancel</a>")
	if strings.Contains(body, "<script") {
		t.Error("the popup needs a script")
	}

	// An article, with details: the page follows it as it follows an answer.
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
	page := h.follow("/ask/summary", askForm("style", "article", "details", "  For the <board>.  "))
	body = page.until("# Draft")
	lacks(t, "summary in the making", body, `<div class="q">Write this conversation up as an article.`+"\n\n"+`For the &lt;board&gt;.</div>`,
		"Writing up the conversation…", "Reading the conversation", `action="/ask/stop"`)
	if strings.Contains(body, "/ask/summary") || strings.Contains(body, "Asking Claude Code") {
		t.Errorf("summary in the making:\n%s", body)
	}
	close(f.gate)
	body = page.rest()
	f.mu.Lock()
	f.gate = nil
	if len(f.sums) != 1 || f.sums[0] != (ask.Summary{Style: ask.Article, Details: "For the <board>."}) ||
		len(f.summed[0]) != 1 || f.summed[0][0].Question != "What is the answer?" || len(f.asked) != 1 {
		t.Errorf("summarized %+v of %+v, asked %q", f.sums, f.summed, f.asked)
	}
	f.mu.Unlock()
	// The write-up names its sources as the answers did.
	lacks(t, "summary", body, `<h1>The answer</h1>`, `title="memo://doc/1 · open in the knowledge base window">The &lt;big&gt; answer</a>`,
		"2s · 1 step ·", "$0.02", "Copy summary", "Regenerate…", "Summarize…")
	if strings.Count(body, "Ask again") != 0 {
		t.Error("a summary is asked again as a question")
	}

	// Summarize again replaces it; an unknown style is the compact one, and
	// an earlier write-up is not written up again.
	h.follow("/ask/retry", askForm()).rest()
	body = h.follow("/ask/summary", askForm("style", "poem")).rest()
	lacks(t, "second summary", body, `<div class="q">Summarize this conversation.</div>`)
	f.mu.Lock()
	if len(f.sums) != 3 || f.sums[1].Style != ask.Article || f.sums[1].Details != "For the <board>." || f.sums[2] != (ask.Summary{Style: ask.Compact}) ||
		len(f.summed[1]) != 1 || len(f.summed[2]) != 1 {
		t.Errorf("summarized %+v of %+v", f.sums, f.summed)
	}
	f.mu.Unlock()
	if strings.Count(body, `<article class="turn`) != 3 {
		t.Errorf("the conversation after two summaries:\n%s", body)
	}
	// A follow-up question has the write-ups in its context.
	h.follow("/ask", askForm("question", "Shorter?")).rest()
	f.mu.Lock()
	if last := f.history[len(f.history)-1]; len(last) != 3 || !strings.HasPrefix(last[1].Question, "Write this conversation up as an article.") || !strings.HasPrefix(last[1].Answer, "# The answer") {
		t.Errorf("follow-up context = %+v", last)
	}
	f.mu.Unlock()
	_, body = h.post("/ask/copy", askForm("n", "2"))
	if len(h.copied) != 1 || !strings.HasPrefix(h.copied[0], "# The answer") || strings.Count(body, "Copied ✓") != 1 {
		t.Errorf("copied %q", h.copied)
	}

	// The history records a write-up as what it is.
	entries, err := h.s.asklog.Entries()
	if err != nil || len(entries) != 5 {
		t.Fatalf("recorded %d entries, %v", len(entries), err)
	}
	if e := entries[1]; e.Kind != asklog.KindSummary || e.Style != ask.Article || e.Context != 1 || e.CostUSD == nil || *e.CostUSD != 0.02 ||
		!strings.HasPrefix(e.Question, "Write this conversation up") || !strings.HasPrefix(e.Answer, "# The answer") || len(e.Titles) != 1 {
		t.Errorf("summary entry = %+v", e)
	}
	if entries[0].Kind != "" || entries[4].Kind != "" {
		t.Errorf("questions recorded as summaries: %+v", entries)
	}
	_, body = h.get(h.s.Origin() + "/ask/log")
	lacks(t, "the history", body, "<dt>Summary</dt><dd>article, of 1 answer</dd>", "<dt>Summary</dt><dd>compact, of 1 answer</dd>")

	// A summary that fails says why, and can be tried again; one that is
	// stopped keeps what there was.
	f.mu.Lock()
	f.err = errors.New("claude: out of budget")
	f.mu.Unlock()
	body = h.follow("/ask/summary", askForm()).rest()
	lacks(t, "failed summary", body, "<b>No answer.</b> claude: out of budget", "Try again")
	f.mu.Lock()
	f.err, f.gate = nil, make(chan struct{})
	f.mu.Unlock()
	page = h.follow("/ask/retry", askForm())
	page.until("# Draft")
	_, body = h.post("/ask/stop", askForm())
	lacks(t, "stopped summary", body, "Stopped before the summary was finished.", "<h1>Draft</h1>", "Try again")
	page.rest()

	// Without a summarizer the page has no button.
	h.s.d.Summarize = nil
	if _, body = h.get(h.s.Origin() + askPage()); strings.Contains(body, "/ask/summary") {
		t.Error("a page that cannot summarize offers to")
	}
}

func TestAskProblems(t *testing.T) {
	h, f := askHarness(t)
	f.err = errors.New("claude: Not <logged> in")
	h.enter(askPage())
	body := h.follow("/ask", askForm("question", "q")).rest()
	lacks(t, "failed page", body, "<b>No answer.</b> claude: Not &lt;logged&gt; in", "Try again", `name="question"`)
	// Nothing to ask, or nothing to ask again: nothing happens.
	h.post("/ask/clear", askForm())
	h.post("/ask", askForm("question", "   "))
	h.post("/ask/retry", askForm())
	if _, body = h.post("/ask/stop", askForm()); !strings.Contains(body, "Ask about work…") || len(f.asked) != 1 {
		t.Errorf("asked %q:\n%s", f.asked, body)
	}
	// Claude Code missing: a warning, no form.
	h.s.d.FindClaude = func(string) (string, error) { return "", ask.ErrNotFound }
	_, body = h.get(h.s.Origin() + askPage())
	if !strings.Contains(body, "Claude Code (claude) not found") || strings.Contains(body, `name="question"`) {
		t.Errorf("without claude:\n%s", body)
	}
	// A server that is gone.
	_, body = h.get(h.s.Origin() + "/ask?server=" + url.QueryEscape("http://127.0.0.1:9"))
	if !strings.Contains(body, "This server is not running") {
		t.Errorf("unknown server:\n%s", body)
	}
	// An mTLS server: explained, no form.
	h.servers[connectServer] = menu.ServerView{Key: connectServer, KB: "work", URL: connectServer, MTLS: true, State: menu.Running}
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }
	_, body = h.get(h.s.Origin() + askPage())
	if !strings.Contains(body, "client certificate") || strings.Contains(body, `name="question"`) {
		t.Errorf("mTLS server:\n%s", body)
	}
}

func TestAskSettings(t *testing.T) {
	h, _ := askHarness(t)
	claude := filepath.Join(t.TempDir(), "claude")
	h.s.d.FindClaude = func(configured string) (string, error) {
		if configured != "" && configured != claude {
			return "", errors.New("claude_binary in tray.json is not an executable: " + configured)
		}
		return "/opt/fake/claude", nil
	}
	// The Ask window says how Claude Code runs and links to its settings.
	body := h.enter(askPage())
	for _, want := range []string{"Claude Code&#39;s own sign-in", "Model <b>haiku</b>", `href="/settings?back=` + strings.ToLower(url.QueryEscape(connectServer)) + `&amp;tab=ask"`} {
		if !strings.Contains(body, want) {
			t.Errorf("ask page lacks %q:\n%s", want, body)
		}
	}
	_, body = h.get(h.s.Origin() + "/settings?" + url.Values{"back": {connectServer}}.Encode())
	for _, want := range []string{`id="panel-ask"`, "Back to Ask", "Claude Code at /opt/fake/claude", `name="ask_max_turns" value="12"`, `name="ask_timeout" value="180"`, "Only for the API key"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	// An API key sign-in needs its key.
	form := func(body string, more url.Values) url.Values {
		f := url.Values{"rev": {rev(t, body)}, "back": {connectServer}, "stop_on_quit": {"on"}, "check_updates": {"on"}}
		for k, v := range more {
			f[k] = v
		}
		return f
	}
	code, got := h.post("/settings", form(body, url.Values{"ask_auth": {"api_key"}}))
	if code != http.StatusUnprocessableEntity || !strings.Contains(got, "enter the API key") {
		t.Errorf("API key sign-in without a key: %d", code)
	}
	code, got = h.post("/settings", form(body, url.Values{
		"claude_path": {claude}, "ask_auth": {"api_key"}, "ask_secret": {" sk-ant-secret "}, "ask_model": {"sonnet"}, "ask_effort": {"low"},
		"ask_max_turns": {"6"}, "ask_timeout": {"180"}, "ask_budget": {"$0.50"}, "ask_instructions": {"Answer in Polish.\r\n"},
		"ask_env": {"HTTPS_PROXY=http://proxy:3128\n# note\n"},
	}))
	if code != 200 || !strings.Contains(got, "Settings saved.") || !strings.Contains(got, "Back to Ask") {
		t.Fatalf("save: %d\n%s", code, got)
	}
	if strings.Contains(got, "sk-ant-secret") {
		t.Error("the settings page shows the key")
	}
	for _, want := range []string{"An API key is stored", `<option value="api_key" selected>`, `name="ask_model" value="sonnet"`, `<option value="low" selected>`, `name="ask_budget" value="0.5"`, "Answer in Polish.</textarea>", "HTTPS_PROXY=http://proxy:3128</textarea>"} {
		if !strings.Contains(got, want) {
			t.Errorf("saved settings page lacks %q", want)
		}
	}
	c := h.cfg()
	want := config.Ask{Auth: "api_key", Model: "sonnet", Effort: "low", MaxTurns: 6, MaxBudgetUSD: 0.5, Instructions: "Answer in Polish.", Env: map[string]string{"HTTPS_PROXY": "http://proxy:3128"}}
	if c.ClaudeBinary != claude || c.Ask == nil || !reflect.DeepEqual(*c.Ask, want) {
		t.Errorf("saved ask = %+v (claude %q)", c.Ask, c.ClaudeBinary)
	}
	raw, _ := os.ReadFile(config.Path(h.home))
	if strings.Contains(string(raw), "sk-ant-secret") {
		t.Error("the key is in tray.json")
	}
	if o, err := ask.Load(h.home); err != nil || o.Secret != "sk-ant-secret" {
		t.Errorf("stored key: %+v, %v", o, err)
	}
	_, body = h.get(h.s.Origin() + askPage())
	if !strings.Contains(body, "Anthropic API key · low effort") || !strings.Contains(body, "Model <b>sonnet</b>") {
		t.Errorf("ask page does not name the new setup:\n%s", body)
	}
	// Saving again with the key field empty keeps the key and the Claude location.
	_, body = h.get(h.s.Origin() + "/settings")
	h.post("/settings", form(body, url.Values{"claude_path": {claude}, "ask_auth": {"api_key"}, "ask_max_turns": {"12"}}))
	if c := h.cfg(); c.ClaudeBinary != claude || c.Ask == nil || c.Ask.Auth != "api_key" || c.Ask.MaxTurns != 0 || !ask.HasSecret(h.home, "api_key") {
		t.Errorf("second save: %+v", c.Ask)
	}
	// Another sign-in deletes the key; all defaults leave no ask block.
	_, body = h.get(h.s.Origin() + "/settings")
	h.post("/settings", form(body, url.Values{"ask_auth": {"bedrock"}, "ask_env": {"AWS_PROFILE=work"}}))
	if c := h.cfg(); c.Ask == nil || c.Ask.Auth != "bedrock" || c.Ask.Env["AWS_PROFILE"] != "work" || ask.HasSecret(h.home, "api_key") {
		t.Errorf("after choosing Bedrock: %+v (key kept: %v)", c.Ask, ask.HasSecret(h.home, "api_key"))
	}
	_, body = h.get(h.s.Origin() + "/settings")
	h.post("/settings", form(body, nil))
	if c := h.cfg(); c.Ask != nil || c.ClaudeBinary != "" {
		t.Errorf("defaults: ask = %+v", c.Ask)
	}
	// Bad values are refused, and nothing is stored.
	_, body = h.get(h.s.Origin() + "/settings")
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"ask_auth": {"password"}}, "auth must be one of"},
		{url.Values{"ask_model": {"--dangerously-skip-permissions"}}, "not a model name"},
		{url.Values{"ask_effort": {"heroic"}}, "effort must be one of"},
		{url.Values{"ask_max_turns": {"many"}}, "not a whole number"},
		{url.Values{"ask_max_turns": {"0"}}, "max_turns must be between"},
		{url.Values{"ask_timeout": {"5"}}, "timeout_seconds must be between"},
		{url.Values{"ask_budget": {"cheap"}}, "not an amount"},
		{url.Values{"ask_env": {"no equals"}}, "Ask, environment for Claude Code, line 1"},
		{url.Values{"ask_env": {"BAD NAME=1"}}, "not a variable name"},
		{url.Values{"ask_auth": {"oauth_token"}, "ask_secret": {"two words"}}, "Ask, token: it contains spaces"},
		{url.Values{"claude_path": {"/does/not/exist"}}, "Claude Code location"},
	} {
		code, got := h.post("/settings", form(body, c.form))
		if code != http.StatusUnprocessableEntity || !strings.Contains(got, c.want) {
			t.Errorf("%v: %d, want an error containing %q", c.form, code, c.want)
		}
	}
	if c := h.cfg(); c.Ask != nil || ask.HasSecret(h.home, "oauth_token") {
		t.Errorf("a refused form was stored: %+v", c.Ask)
	}
}

// Every question lands in the record on disk, with what it cost, and the
// Ask history page shows the record: totals, each question, a selection.
func TestAskHistory(t *testing.T) {
	h, f := askHarness(t)
	_, body := h.get(h.s.Origin() + "/enter?k=" + h.s.secret + "&next=/ask/log")
	lacks(t, "the empty history", body, "<h1>Ask history</h1>", "No questions yet")

	h.follow("/ask", askForm("question", "What is the <answer>?")).rest()
	f.mu.Lock()
	f.err = errors.New("claude: out of budget")
	f.mu.Unlock()
	h.follow("/ask", askForm("question", "And why?")).rest()

	// The conversation shows what the answer cost.
	_, body = h.get(h.s.Origin() + askPage())
	lacks(t, "the conversation", body, "4s · 3 steps · <span", "$0.0125", `href="/ask/log?server=`)

	entries, err := h.s.asklog.Entries()
	if err != nil || len(entries) != 2 {
		t.Fatalf("recorded %+v, %v", entries, err)
	}
	first, second := entries[0], entries[1]
	if first.KB != "work" || first.Server != connectServer || first.Question != "What is the <answer>?" || !strings.Contains(first.Answer, "Forty-two") ||
		first.Outcome != "answered" || first.CostUSD == nil || *first.CostUSD != 0.0125 || first.Turns != 3 || first.DurationMS != 4000 ||
		first.InputTokens != 1200 || first.CacheReadTokens != 56000 || len(first.Steps) != 1 || first.Steps[0].Tool != "search" || first.Context != 0 {
		t.Errorf("first entry = %+v", first)
	}
	if second.Outcome != "failed" || second.Error != "claude: out of budget" || second.CostUSD != nil || second.Context != 1 || second.Answer != "" {
		t.Errorf("second entry = %+v", second)
	}

	_, body = h.get(h.s.Origin() + "/ask/log?" + url.Values{"server": {connectServer}}.Encode())
	lacks(t, "the history", body, "Back to Ask", "2 questions", "What is the &lt;answer&gt;?", "And why?", "<strong>Forty-two.</strong>",
		`<span class="cost">$0.0125</span>`, `<span class="cost">—</span>`, `<span class="outcome">Failed</span>`, "claude: out of budget",
		"<b>$0.0125</b>", "+1 unknown",
		"<dt>Model asked for</dt><dd>haiku</dd>", "<dt>Models that worked</dt><dd>claude-test-1, claude-test-2</dd>", "<dt>Effort</dt><dd>low</dd>",
		"<dt>Sign-in</dt><dd>Claude Code&#39;s own sign-in</dd>", "<dt>Steps</dt><dd>3 steps, 1 lookup</dd>", "<dt>Took</dt><dd>4s, 3.5s of it waiting for the model</dd>",
		"<dt>Limits</dt><dd>12 steps · 3 minutes · $0.50</dd>", "<dt>Instructions</dt><dd>added to the system prompt</dd>",
		"<dt>Input tokens</dt><dd>1,200</dd>", "<dt>Cache read</dt><dd>56,000</dd>", "<dt>Output tokens</dt><dd>340 (20 thinking)</dd>",
		"<dt>claude-test-1</dt><dd>57,000 in, 300 out, $0.0100</dd>", "<dt>claude-test-2</dt><dd>200 in, 40 out, $0.0025</dd>",
		"<dt>Claude&#39;s end</dt><dd>success</dd>", "<dt>Session</dt><dd>session-1</dd>", "<dt>Follow-up</dt><dd>asked with 1 earlier answer</dd>", `Searching for <q class="what">the &lt;answer&gt;</q>`, "The &lt;big&gt; answer", `<option value="work">work</option>`)
	if strings.Count(body, "<details class=\"asked\">") != 2 || strings.Index(body, "And why?") > strings.Index(body, "What is the &lt;answer&gt;?") {
		t.Errorf("the history does not list both questions, newest first:\n%s", body)
	}

	// A selection: by words, by knowledge base.
	_, body = h.get(h.s.Origin() + "/ask/log?q=FORTY")
	lacks(t, "the selection", body, "1 of 2 questions", "Cost of this selection", "Show all")
	if strings.Contains(body, "And why?") {
		t.Error("the selection lists a question without the words")
	}
	if _, body = h.get(h.s.Origin() + "/ask/log?kb=other"); !strings.Contains(body, "No question matches") || !strings.Contains(body, "0 of 2 questions") {
		t.Errorf("another knowledge base:\n%s", body)
	}

	// Clearing asks first.
	_, body = h.get(h.s.Origin() + "/ask/log?clear=1")
	lacks(t, "the question before clearing", body, "Clear the whole history, 2 questions?", `action="/ask/log/clear"`)
	if n, _ := h.s.asklog.Entries(); len(n) != 2 {
		t.Fatal("asking cleared the history")
	}
	h.post("/ask/log/open", url.Values{})
	if len(h.opened) == 0 || !strings.HasSuffix(h.opened[len(h.opened)-1], "ask-log.jsonl") {
		t.Errorf("opened %v", h.opened)
	}
	code, body := h.post("/ask/log/clear", url.Values{})
	if code != 200 || !strings.Contains(body, "The history was cleared.") || !strings.Contains(body, "No questions yet") {
		t.Errorf("clear: %d\n%s", code, body)
	}
	// The open conversation is untouched.
	if _, body = h.get(h.s.Origin() + askPage()); !strings.Contains(body, "And why?") {
		t.Error("clearing the history cleared the conversation")
	}
}

// A long history comes a page at a time.
func TestAskHistoryPages(t *testing.T) {
	h, _ := askHarness(t)
	at := time.Now().Add(-40 * 24 * time.Hour)
	cost := 0.5
	for i := range 2*logPageSize + 3 {
		if err := h.s.asklog.Append(asklog.Entry{Time: at.Add(time.Duration(i) * time.Minute), KB: "work", Question: "question " + strconv.Itoa(i), Outcome: asklog.Answered, CostUSD: &cost}); err != nil {
			t.Fatal(err)
		}
	}
	body := h.enter("/ask/log")
	lacks(t, "page 1", body, "53 questions · page 1 of 3", ">question 52<", `href="/ask/log?page=2"`, "<b>$26.50</b>", "<b>$0.00</b>")
	if strings.Contains(body, ">question 27<") || strings.Contains(body, "Newer") {
		t.Error("page 1 runs on")
	}
	_, body = h.get(h.s.Origin() + "/ask/log?page=9")
	lacks(t, "the last page", body, "page 3 of 3", ">question 0<", `href="/ask/log?page=2"`)
	if strings.Contains(body, "Older") {
		t.Error("the last page offers an older one")
	}
}

func TestAskRegenerate(t *testing.T) {
	h, f := askHarness(t)
	h.enter(askPage())
	h.follow("/ask", askForm("question", "What is the answer?")).rest()
	body := h.follow("/ask/summary", askForm("style", "article", "details", "For the <board>.")).rest()
	// The popup is filled in as the write-up was asked for.
	lacks(t, "the regenerate popup", body, "Regenerate…", `action="/ask/regenerate"`, "<h2>Regenerate this article</h2>",
		`name="style" value="article" checked`, `name="from" value="revise" checked`, `name="from" value="conversation"`,
		`placeholder="What to change: shorter, another audience, a different focus…">For the &lt;board&gt;.</textarea>`)
	if strings.Contains(body, "Summarize again") {
		t.Error("the write-up still offers Summarize again")
	}

	// Revising hands claude the write-up it replaces, with the new
	// instructions, and takes its place.
	body = h.follow("/ask/regenerate", askForm("style", "compact", "details", "  Shorter.  ", "from", "revise")).rest()
	f.mu.Lock()
	if got := f.sums[len(f.sums)-1]; got != (ask.Summary{Style: ask.Compact, Details: "Shorter.", Revise: true, Previous: strings.TrimSpace(f.summary)}) || len(f.summed[len(f.summed)-1]) != 1 {
		t.Errorf("regenerated with %+v of %+v", got, f.summed[len(f.summed)-1])
	}
	f.mu.Unlock()
	lacks(t, "the revision", body, `<div class="q">Revise the write-up, as a summary.`+"\n\nShorter.</div>", "<h2>Regenerate this summary</h2>", ">Shorter.</textarea>")
	if strings.Count(body, `<article class="turn`) != 2 {
		t.Errorf("the revision did not take the write-up's place:\n%s", body)
	}

	// Written anew, it has no earlier write-up; and the record says which.
	h.follow("/ask/regenerate", askForm("style", "article", "from", "conversation")).rest()
	f.mu.Lock()
	if got := f.sums[len(f.sums)-1]; got != (ask.Summary{Style: ask.Article}) {
		t.Errorf("written anew with %+v", got)
	}
	f.mu.Unlock()
	entries, _ := h.s.asklog.Entries()
	if len(entries) != 4 || !entries[2].Revised || entries[2].Details != "Shorter." || entries[2].Replaces != entries[1].ID || entries[3].Revised || entries[3].Replaces != entries[2].ID {
		t.Errorf("recorded %+v", entries)
	}
	_, body = h.get(h.s.Origin() + "/ask/log")
	lacks(t, "the history", body, "<dd>compact, of 1 answer, revising the one before</dd>", "<dt>Asked of it</dt><dd>Shorter.</dd>")

	// A failed revision, tried again, still revises the write-up before it.
	f.mu.Lock()
	f.err = errors.New("claude: out of budget")
	f.mu.Unlock()
	body = h.follow("/ask/regenerate", askForm("details", "Longer.")).rest()
	lacks(t, "failed revision", body, "<b>No answer.</b>", "Try again")
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	h.follow("/ask/retry", askForm()).rest()
	f.mu.Lock()
	if got := f.sums[len(f.sums)-1]; !got.Revise || got.Details != "Longer." || got.Previous != strings.TrimSpace(f.summary) {
		t.Errorf("tried again with %+v", got)
	}
	f.mu.Unlock()

	// Only a write-up is regenerated.
	h.follow("/ask", askForm("question", "And then?")).rest()
	n := len(f.sums)
	h.follow("/ask/regenerate", askForm("details", "x")).rest()
	if len(f.sums) != n {
		t.Error("a question was regenerated as a write-up")
	}
}
