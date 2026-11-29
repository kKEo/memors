package setup

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/asklog"
)

func TestAskPastConversations(t *testing.T) {
	h, f := askHarness(t)
	body := h.enter(askPage())
	lacks(t, "the empty pane", body, `<aside class="past"`, "New conversation", "Conversations show up here")

	h.follow("/ask", askForm("question", "What is the answer?\nIn detail.")).rest()
	h.follow("/ask", askForm("question", "And why?")).rest()
	h.follow("/ask/summary", askForm("style", "compact")).rest()
	// Another knowledge base's conversation is not this window's business.
	if err := h.s.asklog.Append(asklog.Entry{Time: time.Now(), Server: "http://other", KB: "home", Conversation: "elsewhere", Question: "Not here?", Outcome: asklog.Answered}); err != nil {
		t.Fatal(err)
	}
	entries, _ := h.s.asklog.Entries()
	first, summary := entries[0].Conversation, entries[2].ID
	if first == "" || entries[1].Conversation != first || entries[2].Conversation != first {
		t.Fatalf("the conversation was not kept: %+v", entries)
	}

	// A new conversation: the one before stays in the pane, with its summary.
	_, body = h.post("/ask/clear", askForm())
	lacks(t, "the pane", body, `value="`+first+`"><button class="conv"`, `<span class="t">What is the answer?</span>`, "2 questions",
		`name="at" value="`+summary+`"><button class="writeup">Summary`, "Ask about work…")
	if strings.Contains(body, "Not here?") || strings.Contains(body, `class="current"`) {
		t.Errorf("the pane lists another knowledge base, or a current conversation:\n%s", body)
	}
	body = h.follow("/ask", askForm("question", "Something else?")).rest()
	entries, _ = h.s.asklog.Entries()
	second := entries[len(entries)-1].Conversation
	if second == first || strings.Index(body, "Something else?</span>") > strings.Index(body, "What is the answer?</span>") || strings.Count(body, `class="current"`) != 1 {
		t.Errorf("the pane, newest first, the new one current:\n%s", body)
	}
	lacks(t, "the pane", body, `<li class="current" aria-current="true">`+"\n"+`<form method="post" action="/ask/resume"><input type="hidden" name="server" value="`+connectServer+`"><input type="hidden" name="conversation" value="`+second+`">`)

	// Resuming brings the conversation back as it was, summary and all, and
	// a follow-up carries it on.
	_, body = h.post("/ask/resume", askForm("conversation", first))
	lacks(t, "the resumed conversation", body, `<div class="q">What is the answer?`+"\nIn detail.</div>", `<div class="q">And why?</div>`,
		"Summarize this conversation.", "Copy summary", "Regenerate…", "$0.0125", "1 lookup in the knowledge base")
	if strings.Contains(body, `<div class="q">Something else?</div>`) {
		t.Error("the conversation it took the place of is still shown")
	}
	h.follow("/ask", askForm("question", "Third?")).rest()
	f.mu.Lock()
	if hist := f.history[len(f.history)-1]; len(hist) != 3 || hist[0].Question != "What is the answer?\nIn detail." || hist[2].Answer == "" {
		t.Errorf("the follow-up was asked with %+v", hist)
	}
	f.mu.Unlock()
	// Asked again, it is one question in the record's conversation, not two.
	h.follow("/ask/retry", askForm()).rest()
	entries, _ = h.s.asklog.Entries()
	if last := entries[len(entries)-1]; last.Conversation != first || last.Replaces != entries[len(entries)-2].ID {
		t.Errorf("asked again as %+v", last)
	}
	h.post("/ask/clear", askForm())
	_, body = h.post("/ask/resume", askForm("conversation", first))
	if n := strings.Count(body, `<div class="q">Third?</div>`); n != 1 {
		t.Errorf("Third? shows %d times:\n%s", n, body)
	}
	lacks(t, "the pane", body, "3 questions")

	// A summary in the pane goes to it.
	c := *h.c
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.PostForm(h.s.Origin()+"/ask/resume", askForm("conversation", first, "at", summary))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); !strings.HasSuffix(loc, "#t3") {
		t.Errorf("the summary is at %q", loc)
	}

	// Nothing is resumed while a question is answered.
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
	page := h.follow("/ask", askForm("question", "Slow?"))
	body = page.until("Answering from the knowledge base…")
	lacks(t, "the pane meanwhile", body, `<button class="conv" disabled`, `<button disabled title="Start a new conversation; this one stays in the list">New conversation`)
	again := h.follow("/ask/resume", askForm("conversation", second))
	lacks(t, "resumed meanwhile", again.until(`<div class="q">Slow?</div>`), `<div class="q">Slow?</div>`)
	close(f.gate)
	again.rest()
	body = page.rest()
	lacks(t, "the conversation", body, `<div class="q">Slow?</div>`, `<div class="q">Third?</div>`)
}

func TestPastWhen(t *testing.T) {
	now := time.Date(2026, 11, 29, 15, 0, 0, 0, time.Local)
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-time.Hour), "14:00"},
		{now.Add(-20 * time.Hour), "Yesterday"},
		{now.AddDate(0, 0, -5), "24 Nov"},
		{now.AddDate(-1, 0, 0), "29 Nov 2025"},
	} {
		if got := pastWhen(c.t, now); got != c.want {
			t.Errorf("pastWhen(%v) = %q, want %q", c.t, got, c.want)
		}
	}
	if got := pastTitle("  " + strings.Repeat("é", 100) + "\nmore"); got != strings.Repeat("é", maxTitle-1)+"…" {
		t.Errorf("pastTitle = %q", got)
	}
}

func TestAskCarry(t *testing.T) {
	h, f := askHarness(t)
	h.enter(askPage())
	h.follow("/ask", askForm("question", "What is the answer?")).rest()
	body := h.follow("/ask/summary", askForm("style", "compact")).rest()
	lacks(t, "the summary", body, `action="/ask/carry"`, `name="n" value="2"`, "New conversation from it")
	if strings.Count(body, "New conversation from it") != 1 {
		t.Error("an answer offers to begin a conversation from it")
	}
	entries, _ := h.s.asklog.Entries()
	first, summary := entries[0].Conversation, entries[1].ID

	// The new conversation begins with the summary, which the old one keeps.
	_, body = h.post("/ask/carry", askForm("n", "2"))
	lacks(t, "the carried conversation", body, `<article class="turn carried" id="t1">`,
		`<div class="from">Carried on from a summary of the conversation “What is the answer?”</div>`, "<h1>The answer</h1>",
		`title="memo://doc/1 · open in the knowledge base window">The &lt;big&gt; answer</a>`, "The ground for this conversation", "Copy summary",
		`value="`+first+`"><button class="conv"`)
	for _, not := range []string{"Ask again", "Regenerate…", "/ask/summary", "New conversation from it", `<div class="q">`} {
		if strings.Contains(body, not) {
			t.Errorf("the carried conversation shows %q:\n%s", not, body)
		}
	}
	entries, _ = h.s.asklog.Entries()
	carried := entries[len(entries)-1]
	if carried.Kind != asklog.KindCarried || carried.From != summary || carried.Conversation == first || carried.CostUSD != nil || !strings.HasPrefix(carried.Answer, "# The answer") {
		t.Errorf("recorded %+v", carried)
	}
	// The history page lists questions only.
	_, log := h.get(h.s.Origin() + "/ask/log")
	if strings.Contains(log, "Carried on from") || !strings.Contains(log, "2 questions") {
		t.Errorf("the history lists the carried summary:\n%s", log)
	}

	// A follow-up has the summary as its context, and can be written up with it.
	body = h.follow("/ask", askForm("question", "And then?")).rest()
	f.mu.Lock()
	if hist := f.history[len(f.history)-1]; len(hist) != 1 || !strings.HasPrefix(hist[0].Question, "Carried on from") || !strings.HasPrefix(hist[0].Answer, "# The answer") {
		t.Errorf("the follow-up was asked with %+v", hist)
	}
	f.mu.Unlock()
	lacks(t, "the pane", body, `<span class="t">And then?</span><span class="when">`)
	h.follow("/ask/summary", askForm()).rest()
	f.mu.Lock()
	if got := f.summed[len(f.summed)-1]; len(got) != 2 || !strings.HasPrefix(got[0].Question, "Carried on from") {
		t.Errorf("written up from %+v", got)
	}
	f.mu.Unlock()

	// Resumed, it begins with the summary still; it stays first however long
	// the conversation gets.
	h.post("/ask/clear", askForm())
	_, body = h.post("/ask/resume", askForm("conversation", carried.Conversation))
	lacks(t, "the resumed conversation", body, `<article class="turn carried" id="t1">`, `<div class="q">And then?</div>`)
	for i := range maxHistory {
		h.follow("/ask", askForm("question", "More "+strconv.Itoa(i)+"?")).rest()
	}
	h.s.mu.Lock()
	c := h.s.asks[connectServer]
	if len(c.history) != maxHistory || !c.history[0].Carried {
		t.Errorf("kept %d exchanges, the first carried: %v", len(c.history), c.history[0].Carried)
	}
	h.s.mu.Unlock()
	// Only a write-up is carried.
	h.post("/ask/carry", askForm("n", "2"))
	h.s.mu.Lock()
	if h.s.asks[connectServer] != c {
		t.Error("a question was carried into a new conversation")
	}
	h.s.mu.Unlock()
}
