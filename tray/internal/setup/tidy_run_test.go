package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
	"github.com/kKEo/memors/tray/internal/menu"
)

// fakeJobber stands in for Claude Code doing a job: each round it reports
// its events, does what a test told it to (do), and says what it cost.
type fakeJobber struct {
	mu     sync.Mutex
	jobs   []ask.Job
	srvs   []ask.Server
	events []ask.Event
	cost   float64
	err    error
	stop   string        // claude's stop reason
	do     func(n int)   // what round n (from 1) does to the knowledge base
	gate   chan struct{} // when set, a round waits here, or for Stop
	began  chan struct{} // receives once a round has begun
}

func (f *fakeJobber) Job(ctx context.Context, srv ask.Server, j ask.Job, progress func(ask.Event)) (ask.Answer, error) {
	f.mu.Lock()
	f.jobs, f.srvs = append(f.jobs, j), append(f.srvs, srv)
	n, gate, err, do := len(f.jobs), f.gate, f.err, f.do
	f.mu.Unlock()
	for _, e := range f.events {
		progress(e)
	}
	if f.began != nil {
		select {
		case f.began <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ask.Answer{Model: j.Model}, ask.ErrStopped
		}
	}
	if do != nil {
		do(n)
	}
	a := ask.Answer{Text: fmt.Sprintf("Round %d done.", n), Turns: 6, Took: 3 * time.Second, Cost: f.cost, CostKnown: true,
		StopReason: "success", Model: j.Model, MaxTurns: j.MaxTurns, Timeout: j.Timeout, MaxBudgetUSD: j.MaxBudgetUSD}
	if f.stop != "" {
		a.StopReason = f.stop
	}
	return a, err
}

func (f *fakeJobber) seen() []ask.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.jobs)
}

// runHarness is a tidyHarness with Claude Code faked, and items waiting to
// be written in the namespace "default".
func runHarness(t *testing.T, items int) (*harness, *fakeKB, *fakeJobber) {
	t.Helper()
	h, kb := tidyHarness(t)
	for i := 1; i <= items; i++ {
		kb.listing.Items = append(kb.listing.Items, kbcli.Item{ID: fmt.Sprintf("w%d", i), Namespace: "default", Kind: "page", Subject: fmt.Sprintf("Topic %d", i), Payload: json.RawMessage(`{}`)})
	}
	j := &fakeJobber{cost: 0.25, events: []ask.Event{{Tool: "compact"}, {Text: "Writing the page."}, {Tool: "submit", Detail: "Topic"}}}
	h.s.d.Job = j.Job
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }
	return h, kb, j
}

// closeItems makes a round close n of the open items, oldest first.
func closeItems(kb *fakeKB, n int) func(int) {
	return func(int) {
		kb.mu.Lock()
		defer kb.mu.Unlock()
		kb.listing.Items = kb.listing.Items[min(n, len(kb.listing.Items)):]
	}
}

// waitRun waits for the run on "work" to be over.
func waitRun(t *testing.T, h *harness) runView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if run := h.s.runOf("work"); run != nil && run.over() {
			h.s.mu.Lock()
			defer h.s.mu.Unlock()
			return run.view()
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the run never ended")
	return runView{}
}

func rounds(t *testing.T, h *harness) []asklog.Entry {
	t.Helper()
	entries, err := h.s.asklog.Entries()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// The Compact page lists what there is to write and starts a run; the run
// goes round by round until nothing is left, and the page follows it.
func TestTidyCompactRun(t *testing.T) {
	h, kb, j := runHarness(t, 7)
	j.do = closeItems(kb, 5)
	body := h.enter(tidyPath("/tidy/compact", "ns", "default"))
	lacks(t, "compact page", body, "<h1>Compact <b>work</b></h1>", "<td>Page</td><td>Topic 1</td>", "Write with <b>sonnet</b>", "at most $5.00 in all",
		`<button class="primary">Start</button>`, `class="current" aria-current="page">Compact</a>`)
	if strings.Contains(body, "/tidy/stop") || strings.Contains(body, "<script") || strings.Contains(body, `http-equiv="refresh"`) {
		t.Errorf("an idle page:\n%s", body)
	}

	// The first round waits until the page follows the run, so the page
	// is seen following it; later rounds go straight through.
	j.gate, j.began = make(chan struct{}), make(chan struct{}, 1)
	f := h.follow("/tidy/compact", tidyForm("ns", "default"))
	f.until("Round 1 of at most 10")
	<-j.began
	close(j.gate)
	page := f.rest()
	lacks(t, "followed run", page,
		"Claude Code is working", `action="/tidy/stop"`, "Looking for what needs writing",
		`<div class="step milestone"><span> <b class="what">Round 1 of at most 10 · 7 items to write</b></span></div>`,
		`<div class="step"><span>Looking for what needs writing</span></div>`,
		`<div class="draft">Writing the page.</div>`,
		`<div class="step"><span>Submitting <b class="what">Topic</b></span></div>`,
		"Round 2 of at most 10 · 2 items to write",
		`<div class="banner ok">Everything is written.</div>`, "<dt>Rounds</dt><dd>2</dd>", "$0.5000 of $5.00", "<dt>Done</dt><dd>7</dd>")
	if strings.Contains(page, "<script") {
		t.Error("the page carries script")
	}

	v := waitRun(t, h)
	if v.Live || v.Rounds != 2 || v.Did != 7 || v.Left != 0 || v.Err != "" || v.Stopped {
		t.Fatalf("run = %+v", v)
	}
	jobs := j.seen()
	if len(jobs) != 2 {
		t.Fatalf("claude ran %d times", len(jobs))
	}
	for _, job := range jobs {
		if !slices.Equal(job.Tools, []string{"compact", "submit", "read", "search"}) || job.Model != "sonnet" || job.MaxTurns != config.DefaultTidyTurns ||
			job.Timeout != config.DefaultTidyTimeout*time.Second || !strings.Contains(job.Prompt, `compact(namespace: "default"`) {
			t.Errorf("job = %+v", job)
		}
		for _, tool := range []string{"promote", "forget", "ingest", "remember"} {
			if slices.Contains(job.Tools, tool) {
				t.Errorf("the compaction job may call %s", tool)
			}
		}
	}
	if jobs[0].MaxBudgetUSD != 5 || jobs[1].MaxBudgetUSD != 4.75 {
		t.Errorf("round budgets = %v, %v; want what is left of the run's", jobs[0].MaxBudgetUSD, jobs[1].MaxBudgetUSD)
	}
	if h.s.tidyBusy("work") {
		t.Error("the knowledge base is still claimed after the run")
	}
	// Every scan the run made was a scan, so what earlier rounds unlock is found.
	scans := 0
	for _, c := range kb.seen() {
		if c == "scan default" {
			scans++
		}
	}
	if scans != 3 {
		t.Errorf("scans = %d, want one before the first round and one after each: %v", scans, kb.seen())
	}

	// Each round is in the record with what it cost, and is no conversation.
	entries := rounds(t, h)
	if len(entries) != 2 {
		t.Fatalf("record has %d entries", len(entries))
	}
	for i, e := range entries {
		if e.Kind != asklog.KindCompact || e.KB != "work" || e.CostUSD == nil || *e.CostUSD != 0.25 || e.Conversation == "" || e.Conversation != entries[0].Conversation ||
			e.Question != fmt.Sprintf("Compact default (round %d)", i+1) || e.Model != "sonnet" || len(e.Steps) != 2 {
			t.Errorf("entry %d = %+v", i, e)
		}
	}
	if convs := asklog.Conversations(entries); len(convs) != 0 {
		t.Errorf("tidy rounds show as %d conversations", len(convs))
	}

	// Afterwards the page shows the outcome and offers another run.
	_, body = h.get(h.s.Origin() + tidyPath("/tidy/compact", "ns", "default"))
	lacks(t, "page after the run", body, "Everything is written.", "Last run · default", "Nothing is waiting to be written", `<button class="primary">Start</button>`,
		"What it did: 7 steps", `<div class="step milestone"><span> <b class="what">Round 2 of at most 10 · 2 items to write</b></span></div>`)
	if strings.Contains(body, "Claude Code is working") || strings.Contains(body, `action="/tidy/stop"`) {
		t.Errorf("a finished run still shows as working:\n%s", body)
	}
}

// A round that changes nothing ends the run: another would do the same.
func TestTidyCompactStopsWithoutProgress(t *testing.T) {
	h, _, j := runHarness(t, 3)
	h.enter(tidyPath("/tidy/compact"))
	page := h.follow("/tidy/compact", tidyForm("ns", "default")).rest()
	lacks(t, "run without progress", page, "Stopped: the last round wrote nothing. What is left may need you.", "<dt>Done</dt><dd>0 · 3 left</dd>")
	if n := len(j.seen()); n != 1 {
		t.Errorf("claude ran %d times, want 1", n)
	}
	// A round that failed and changed nothing is a failure of the run.
	j.err = errors.New("claude: Reached maximum number of turns (60)")
	page = h.follow("/tidy/compact", tidyForm("ns", "default")).rest()
	lacks(t, "failed run", page, "The run did not finish.", "Reached maximum number of turns")
}

// The run stops at its budget, and at its round limit.
func TestTidyCompactBudgetAndRounds(t *testing.T) {
	h, kb, j := runHarness(t, 9)
	j.do, j.cost = closeItems(kb, 1), 3
	h.enter(tidyPath("/tidy/compact"))
	page := h.follow("/tidy/compact", tidyForm("ns", "default")).rest()
	lacks(t, "run over budget", page, "Stopped: the budget of $5.00 is used up.", "$6.00 of $5.00", "<dt>Done</dt><dd>2 · 7 left</dd>")
	if jobs := j.seen(); len(jobs) != 2 || jobs[1].MaxBudgetUSD != 2 {
		t.Errorf("jobs = %+v", jobs)
	}

	if err := (&config.Config{Tidy: &config.Tidy{Rounds: 2, MaxBudgetUSD: 100, Model: "opus"}}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	page = h.follow("/tidy/compact", tidyForm("ns", "default")).rest()
	lacks(t, "run at its round limit", page, "Stopped after 2 rounds.", "<dt>Model</dt><dd>opus</dd>", "<dt>Done</dt><dd>2 · 5 left</dd>")

	// claude saying the budget ended it is the budget, too.
	j.stop, j.cost = "error_max_budget_usd", 0.1
	j.err = errors.New("claude: budget")
	page = h.follow("/tidy/compact", tidyForm("ns", "default")).rest()
	lacks(t, "run claude stopped at the budget", page, "Stopped: the budget of $100.00 is used up.")
}

// Stop ends the run where it is; the page comes back with what was done.
func TestTidyCompactStop(t *testing.T) {
	h, kb, j := runHarness(t, 4)
	j.gate, j.began = make(chan struct{}), make(chan struct{}, 1)
	h.enter(tidyPath("/tidy/compact"))
	f := h.follow("/tidy/compact", tidyForm("ns", "default"))
	f.until("Round 1 of at most 10")
	<-j.began

	// Meanwhile nothing else may change the knowledge base, and another
	// page only reports the run.
	if _, body := h.post("/tidy/scan", tidyForm()); !strings.Contains(body, "Something else is working on this knowledge base") {
		t.Errorf("a scan during a run:\n%s", body)
	}
	if _, body := h.post("/tidy/compact", tidyForm("ns", "notes")); !strings.Contains(body, "The run did not start.") || !strings.Contains(body, "Follow it") {
		t.Errorf("a second run:\n%s", body)
	}
	if n := len(j.seen()); n != 1 {
		t.Fatalf("claude was started %d times", n)
	}

	code, body := h.post("/tidy/stop", tidyForm("ns", "default"))
	if code != 200 || !strings.Contains(body, "Stopped from the window.") {
		t.Fatalf("stop: %d\n%s", code, body)
	}
	lacks(t, "followed page after stop", f.rest(), "Stopped from the window.")
	v := waitRun(t, h)
	if !v.Stopped || v.Err != "" || v.Rounds != 1 {
		t.Errorf("run = %+v", v)
	}
	if e := rounds(t, h); len(e) != 1 || e[0].Outcome != asklog.Stopped {
		t.Errorf("record = %+v", e)
	}
	if n := len(kb.seen()); n == 0 || h.s.tidyBusy("work") {
		t.Errorf("after stop: calls %d, busy %v", n, h.s.tidyBusy("work"))
	}
}

// A run does not start when Claude Code is missing, the server asks for a
// client certificate, or nothing may be changed; with nothing to write it
// ends at once.
func TestTidyCompactCannotStart(t *testing.T) {
	h, _, j := runHarness(t, 2)
	h.enter(tidyPath("/tidy/compact"))

	h.s.d.FindClaude = func(string) (string, error) { return "", ask.ErrNotFound }
	_, body := h.get(h.s.Origin() + tidyPath("/tidy/compact"))
	lacks(t, "page without claude", body, `<button class="primary" disabled>Start</button>`, "Claude Code (claude) not found")
	if _, body := h.post("/tidy/compact", tidyForm("ns", "default")); !strings.Contains(body, "The run did not start.") {
		t.Errorf("start without claude:\n%s", body)
	}
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }

	h.setServer(func(v *menu.ServerView) { v.MTLS = true })
	if _, body := h.post("/tidy/compact", tidyForm("ns", "default")); !strings.Contains(body, "client certificate") {
		t.Errorf("start against mTLS:\n%s", body)
	}
	h.setServer(func(v *menu.ServerView) { v.Snapshot.Version = "0.9.0" })
	if _, body := h.post("/tidy/compact", tidyForm("ns", "default")); !strings.Contains(body, "Restart the server from the menu bar") {
		t.Errorf("start against another version:\n%s", body)
	}
	h.setServer(func(v *menu.ServerView) {})
	if _, body := h.post("/tidy/compact", tidyForm("ns", "not a name")); !strings.Contains(body, "Choose a namespace first.") {
		t.Errorf("start without a namespace:\n%s", body)
	}
	if n := len(j.seen()); n != 0 {
		t.Fatalf("claude ran %d times", n)
	}

	page := h.follow("/tidy/compact", tidyForm("ns", "notes")).rest()
	lacks(t, "run with nothing to write", page, "Nothing needs writing.")
	if n := len(j.seen()); n != 0 {
		t.Errorf("claude ran %d times for nothing", n)
	}
}

// The overview says a run is on, and afterwards what the last one was;
// the Ask history shows what tidying cost next to the questions.
func TestTidyLastRunAndCost(t *testing.T) {
	h, kb, j := runHarness(t, 6)
	j.do = closeItems(kb, 5)
	if body := h.enter(tidyPath("/tidy")); strings.Contains(body, "Last run") {
		t.Errorf("a knowledge base that was never tidied shows a last run:\n%s", body)
	}
	j.gate, j.began = make(chan struct{}), make(chan struct{}, 1)
	f := h.follow("/tidy/compact", tidyForm("ns", "default"))
	f.until("Round 1")
	<-j.began
	_, body := h.get(h.s.Origin() + tidyPath("/tidy"))
	lacks(t, "overview during a run", body, "Compacting default now.", `href="/tidy/compact?ns=default&amp;server=`, `<button disabled>Look for new work</button>`)
	close(j.gate)
	f.rest()
	waitRun(t, h)

	_, body = h.get(h.s.Origin() + tidyPath("/tidy"))
	lacks(t, "overview after a run", body, "Last run: A compaction, just now · 2 rounds · $0.5000")

	// A question in the record is not a tidy round.
	cost := 0.01
	if err := h.s.asklog.Append(asklog.Entry{ID: "q1", Conversation: "c1", Time: time.Now(), Server: tidyServer, KB: "work", Question: "why?", Outcome: asklog.Answered, CostUSD: &cost}); err != nil {
		t.Fatal(err)
	}
	_, body = h.get(h.s.Origin() + "/ask/log")
	lacks(t, "history with tidy rounds", body, "Of it, tidying", `$0.5000 <span class="muted">in 2 rounds</span>`, "<b>$0.5100</b>", "Compact default (round 2)", "one round of a compaction")
	_, body = h.get(h.s.Origin() + "/ask/log?q=why")
	if strings.Contains(body, "Of it, tidying") {
		t.Error("a selection without tidy rounds shows their column")
	}
}
