package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
)

// A run is Claude Code working on a knowledge base in the background: a
// compaction, or learning from documents. It goes in rounds. Each round is
// claude started afresh on the next few items, so its context (and what it
// costs) does not grow with the run; between rounds the window looks at
// what is left and decides whether to go on. One run at a time works on a
// knowledge base. Closing the window does not stop it: the page follows
// the run, it does not own it.

// The kinds of run.
const (
	runCompact = "compact"
	runLearn   = "learn"
)

// tidyRun is one run. Its fields are guarded by Server.mu once it started;
// the outcome is set before stream.done closes.
type tidyRun struct {
	stream
	id      string // also the "conversation" of its rounds in the record
	kind    string
	server  string
	kb, ns  string
	started time.Time
	model   string
	budget  float64

	// The outcome.
	ended     time.Time
	rounds    int
	cost      float64
	costKnown bool
	stopped   bool
	err       string
	reason    string // how it ended, in words
	left      int    // what is still to do
	did       int    // what got done
}

// runView is a run as a page shows it.
type runView struct {
	Kind, NS  string
	Live      bool
	Started   time.Time
	Model     string
	Budget    string
	Rounds    int
	Cost      string
	Took      string
	Stopped   bool
	Err       string
	Reason    string
	Left, Did int
	Steps     []step // what it did, once it is over: tool calls and its own remarks
}

// maxRunSteps bounds the steps a finished run lists.
const maxRunSteps = 600

// view copies what a page shows of r. Call with s.mu held.
func (r *tidyRun) view() runView {
	v := runView{Kind: r.kind, NS: r.ns, Live: !r.over(), Started: r.started, Model: r.model, Budget: money(r.budget),
		Rounds: r.rounds, Stopped: r.stopped, Err: r.err, Reason: r.reason, Left: r.left, Did: r.did}
	if r.costKnown {
		v.Cost = money(r.cost)
	}
	if !r.ended.IsZero() {
		v.Took = r.ended.Sub(r.started).Round(time.Second).String()
	}
	if !v.Live {
		for _, e := range r.events {
			if e.Tool != "" && len(v.Steps) < maxRunSteps {
				v.Steps = append(v.Steps, step{Tool: e.Tool, Detail: e.Detail})
			}
		}
	}
	return v
}

// runOf is kb's current run, or its last one; nil when it had none.
func (s *Server) runOf(kb string) *tidyRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tidyRuns[kb]
}

// modelReady says why Claude Code cannot work on t's knowledge base; ""
// when it can.
func (s *Server) modelReady(t tidyTarget) string {
	switch {
	case s.d.Job == nil:
		return "This build of MemoRS Tray cannot run Claude Code."
	case t.Problem != "":
		return t.Problem
	case t.ReadOnly != "":
		return t.ReadOnly
	case t.View.MTLS:
		return ask.ErrMTLS.Error()
	}
	if s.d.FindClaude != nil {
		claude := ""
		if t.Config != nil {
			claude = t.Config.ClaudeBinary
		}
		if _, err := s.d.FindClaude(claude); err != nil {
			return err.Error()
		}
	}
	return ""
}

// startRun begins a run on t's knowledge base unless something else is
// working on it; it returns why it did not start. work does the run and
// fills in its outcome.
func (s *Server) startRun(t tidyTarget, kind, ns string, work func(ctx context.Context, r *tidyRun, ts config.Tidy)) string {
	if why := s.modelReady(t); why != "" {
		return why
	}
	return s.beginRun(t, kind, ns, work)
}

// startStore begins a run that needs no model: it only stores files.
func (s *Server) startStore(t tidyTarget, work func(ctx context.Context, r *tidyRun, ts config.Tidy)) string {
	switch {
	case t.Problem != "":
		return t.Problem
	case t.ReadOnly != "":
		return t.ReadOnly
	}
	return s.beginRun(t, runStore, "", work)
}

// beginRun starts the run in the background, once the knowledge base is
// claimed for it.
func (s *Server) beginRun(t tidyTarget, kind, ns string, work func(ctx context.Context, r *tidyRun, ts config.Tidy)) string {
	if !s.tidyClaim(t.View.KB) {
		return "Something else is working on this knowledge base. Try again when it is done."
	}
	ts := config.Tidy{}
	if t.Config != nil {
		ts = t.Config.TidySettings()
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	r := &tidyRun{stream: newStream(cancel), id: asklog.NewID(now), kind: kind, server: t.Server, kb: t.View.KB, ns: ns,
		started: now, model: ts.ModelName(), budget: ts.Budget()}
	s.mu.Lock()
	if s.tidyRuns == nil {
		s.tidyRuns = map[string]*tidyRun{}
	}
	s.tidyRuns[t.View.KB] = r
	s.mu.Unlock()
	go func() {
		defer cancel()
		work(ctx, r, ts)
		s.mu.Lock()
		r.ended = time.Now()
		s.mu.Unlock()
		s.tidyRelease(r.kb)
		close(r.done)
	}()
	return ""
}

// mark adds a remark of the run itself to what the page shows.
func (s *Server) mark(r *tidyRun, kind, text string) {
	s.push(&r.stream, ask.Event{Tool: kind, Detail: text})
}

// askServer is t's server as claude reaches it.
func (s *Server) askServer(t tidyTarget) ask.Server {
	v := t.View
	return ask.Server{URL: v.URL, Auth: v.Auth, TokenFile: v.TokenFile, DefaultTokenFile: filepath.Join(s.d.Home, "http-token"), MTLS: v.MTLS}
}

// round runs one round of r as job, records it, and adds what it cost to
// the run. It returns claude's last words and what went wrong.
func (s *Server) round(ctx context.Context, r *tidyRun, srv ask.Server, job ask.Job, what string) (ask.Answer, error) {
	started := time.Now()
	from := 0
	s.mu.Lock()
	from = len(r.events)
	r.rounds++
	n := r.rounds
	s.mu.Unlock()
	a, err := s.d.Job(ctx, srv, job, func(e ask.Event) { s.push(&r.stream, e) })

	e := asklog.Entry{ID: asklog.NewID(started), Conversation: r.id, Time: started, Server: r.server, KB: r.kb,
		Kind: r.kind, Question: fmt.Sprintf("%s (round %d)", what, n), Answer: a.Text, Outcome: asklog.Answered}
	fillRun(&e, a)
	switch {
	case errors.Is(err, ask.ErrStopped):
		e.Outcome = asklog.Stopped
	case err != nil:
		e.Outcome, e.Error = asklog.Failed, err.Error()
	}
	if e.DurationMS == 0 {
		e.DurationMS = time.Since(started).Milliseconds()
	}
	s.mu.Lock()
	for _, ev := range r.events[from:] {
		if ev.Tool != "" && !strings.HasPrefix(ev.Tool, "#") {
			e.Steps = append(e.Steps, asklog.Step{Tool: ev.Tool, Detail: ev.Detail})
		}
	}
	if a.CostKnown {
		r.cost += a.Cost
		r.costKnown = true
	}
	s.mu.Unlock()
	if lerr := s.asklog.Append(e); lerr != nil {
		s.d.Logf("ask history: %v", lerr)
	}
	return a, err
}

// spent is what r has cost so far.
func (s *Server) spent(r *tidyRun) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.cost
}

// finish records how r ended. With err it failed; a stop from the window
// is no failure.
func (s *Server) finish(r *tidyRun, reason string, did, left int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.reason, r.did, r.left = reason, did, left
	switch {
	case errors.Is(err, ask.ErrStopped) || errors.Is(err, context.Canceled):
		r.stopped = true
		r.reason = "Stopped from the window."
	case err != nil:
		r.err = err.Error()
	}
}

// compactTools are the tools the compaction job gets: it lists work, looks
// things up and hands pages back. It can neither store documents nor
// record facts, and never promote or forget.
var compactTools = []string{"compact", "submit", "read", "search"}

// compactBatch is how many items one round takes.
const compactBatch = 5

// compactSystem tells claude what a compaction round is.
const compactSystem = `You tidy one knowledge base, served by the "memors" MCP server, by doing the writing work it proposes. ` +
	`You work through its tools only: compact lists work items, each with the material it is to be written from; read and search look things up; submit hands a result back. ` +
	`For each item, write what it asks for from its material alone, never from general knowledge, and after each statement cite the memo:// address of the passage it comes from, exactly as given. ` +
	`An item of kind page or stale wants a summary page of one topic. An outline item wants the chapters of the book: for each a title, a sentence on what it covers, and its members. A topic item wants the page of one chapter, and an overview item the overview of the whole. ` +
	`Submit each result first with dry_run: true and read the checks: what the page left out, sentences nothing backs, quotes that are not word for word. Fix what they report, then submit it for real. ` +
	`Never decide a conflict, merge or duplicate item and never answer a question item: a person does that. If an item cannot be done from its material, leave it open and go on to the next. ` +
	`When you have handled the items you were given, stop, and say in one or two plain sentences what you wrote and what you left.`

// compactPrompt asks for one round on ns.
func compactPrompt(ns string) string {
	return fmt.Sprintf(`Namespace: %q.

Call compact(namespace: %q, kinds: ["page", "stale", "outline", "topic", "overview"], limit: %d) once, and do the items it returns, in the order given. Do not call compact again after that: the next round takes what is left.`, ns, ns, compactBatch)
}

// itemIDs is the set of ids in l, sorted.
func itemIDs(l kbcli.Listing) []string {
	ids := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		ids = append(ids, it.ID)
	}
	sort.Strings(ids)
	return ids
}

// minBudget is the least a round is started with.
const minBudget = 0.01

// compactRun writes what ns needs written, round by round, until nothing
// is left, a round changes nothing, the budget is used up, the round limit
// is reached or the window stops it.
func (s *Server) compactRun(t tidyTarget) func(ctx context.Context, r *tidyRun, ts config.Tidy) {
	srv := s.askServer(t)
	return func(ctx context.Context, r *tidyRun, ts config.Tidy) {
		s.mark(r, markNote, "Looking for what needs writing")
		open, err := t.KB.Items(ctx, r.ns, kbcli.WriterKinds, true)
		if err != nil {
			s.finish(r, "", 0, 0, err)
			return
		}
		first := len(open.Items)
		if first == 0 {
			s.finish(r, "Nothing needs writing.", 0, 0, nil)
			return
		}
		// done counts what closed: an item that was open and is not any more.
		closed := map[string]bool{}
		before := itemIDs(open)
		for round := 1; ; round++ {
			left := len(open.Items)
			if round > ts.MaxRounds() {
				s.finish(r, fmt.Sprintf("Stopped after %s.", plural(ts.MaxRounds(), "round")), len(closed), left, nil)
				return
			}
			remaining := ts.Budget() - s.spent(r)
			if remaining < minBudget {
				s.finish(r, fmt.Sprintf("Stopped: the budget of %s is used up.", money(ts.Budget())), len(closed), left, nil)
				return
			}
			s.mark(r, markRound, fmt.Sprintf("Round %d of at most %d · %s to write", round, ts.MaxRounds(), plural(left, "item")))
			job := ask.Job{Name: "tidy compact", System: compactSystem, Prompt: compactPrompt(r.ns), Tools: compactTools,
				Model: ts.ModelName(), Effort: ts.Effort, MaxTurns: ts.Turns(), Timeout: time.Duration(ts.Timeout()) * time.Second,
				MaxBudgetUSD: remaining, Instructions: ts.Instructions}
			a, runErr := s.round(ctx, r, srv, job, "Compact "+r.ns)
			if errors.Is(runErr, ask.ErrStopped) || ctx.Err() != nil {
				s.finish(r, "", len(closed), left, ask.ErrStopped)
				return
			}
			// Written pages unlock chapters, and chapters the overview, so
			// what is left is found by scanning again.
			now, err := t.KB.Items(ctx, r.ns, kbcli.WriterKinds, true)
			if err != nil {
				s.finish(r, "", len(closed), left, err)
				return
			}
			after := itemIDs(now)
			for _, id := range before {
				if !slices.Contains(after, id) {
					closed[id] = true
				}
			}
			open, left = now, len(now.Items)
			switch {
			case left == 0:
				s.finish(r, "Everything is written.", len(closed), 0, nil)
				return
			case a.StopReason == "error_max_budget_usd":
				s.finish(r, fmt.Sprintf("Stopped: the budget of %s is used up.", money(ts.Budget())), len(closed), left, nil)
				return
			case slices.Equal(before, after):
				// Nothing closed and nothing new opened: another round
				// would do the same again.
				if runErr != nil {
					s.finish(r, "", len(closed), left, runErr)
				} else {
					s.finish(r, "Stopped: the last round wrote nothing. What is left may need you.", len(closed), left, nil)
				}
				return
			case runErr != nil:
				s.mark(r, markNote, "The round ended early: "+runErr.Error())
			}
			before = after
		}
	}
}

// tidyWork is one open item on the Compact page.
type tidyWork struct {
	Kind, What string
}

type tidyCompactData struct {
	Nav       tidyNav
	Problem   string
	Why       string // why a run cannot start; "" when it can
	Items     []tidyWork
	More      int // items beyond the ones listed
	Run       *runView
	Elsewhere bool // the run is of another kind or namespace than this page
	Followed  bool // the page followed the run to its end, and its log is still open
	Model     string
	Budget    string
	Rounds    int
	Settings  string
	Started   string // why a run that was asked for did not start
}

// maxListed bounds the items a page lists.
const maxListed = 40

// workLabel words one open item.
func workLabel(it kbcli.Item) tidyWork {
	what := it.Subject
	switch it.Kind {
	case "page":
		return tidyWork{"Page", what}
	case "stale":
		return tidyWork{"Stale page", what}
	case "outline":
		return tidyWork{"Outline", "the chapters of the book"}
	case "topic":
		return tidyWork{"Chapter", what}
	case "overview":
		return tidyWork{"Overview", "of the whole namespace"}
	}
	return tidyWork{it.Kind, what}
}

// tidyCompactPage shows what there is to write and the last run; while a
// run is on, it follows it.
func (s *Server) tidyCompactPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	q := r.URL.Query()
	t, ok := s.tidyFor(ctx, q.Get("server"))
	if !ok {
		s.tidyGone(w)
		return
	}
	d := tidyCompactData{Problem: t.Problem, Settings: "/settings?tab=tidy", Started: q.Get("err")}
	var summary []kbcli.Namespace
	if t.Problem == "" {
		var err error
		if summary, err = t.KB.Summary(ctx); err != nil {
			d.Problem = t.trouble(err)
		}
	}
	d.Nav = t.nav(tidyCompact, "/tidy/compact", q.Get("ns"), summary)
	ts := config.Tidy{}
	if t.Config != nil {
		ts = t.Config.TidySettings()
	}
	d.Model, d.Budget, d.Rounds = ts.ModelName(), money(ts.Budget()), ts.MaxRounds()
	run := s.runOf(t.View.KB)
	live := run != nil && !run.over()
	if d.Problem == "" && !live {
		if l, err := t.KB.Items(ctx, d.Nav.NS, kbcli.WriterKinds, false); err != nil {
			d.Problem = t.trouble(err)
		} else {
			for i, it := range l.Items {
				if i >= maxListed {
					d.More = len(l.Items) - maxListed
					break
				}
				d.Items = append(d.Items, workLabel(it))
			}
		}
	}
	if d.Problem == "" {
		d.Why = s.modelReady(t)
	}
	mine := func(run *tidyRun) bool { return run.kind == runCompact && run.ns == d.Nav.NS }
	s.runPage(w, r, "tidy_compact", page{Title: "Compact " + t.View.KB}, run, mine, func(v *runView, elsewhere, followed bool) any {
		d.Run, d.Elsewhere, d.Followed = v, elsewhere, followed
		return d
	})
}

// runPage renders a page that may follow a run: name+"_top" as far as the
// run's log, then what the run does as it happens, then name+"_bottom"
// with the outcome. data builds the page's data around the run as it is
// now; elsewhere says the run is not one of the page's (mine says which
// are), which then only reports it, and followed that the page followed
// the run to its end, so its log is still open in the document.
func (s *Server) runPage(w http.ResponseWriter, r *http.Request, name string, p page, run *tidyRun, mine func(*tidyRun) bool, data func(v *runView, elsewhere, followed bool) any) {
	var v *runView
	elsewhere := false
	if run != nil {
		s.mu.Lock()
		rv := run.view()
		s.mu.Unlock()
		v = &rv
		elsewhere = !mine(run)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	p.Data = data(v, elsewhere, false)
	if !s.part(w, name+"_top", p) {
		return
	}
	if v != nil && v.Live && !elsewhere {
		if !s.follow(w, r, &run.stream) {
			return // the window went away; the run carries on
		}
		s.mu.Lock()
		rv := run.view()
		s.mu.Unlock()
		p.Data = data(&rv, false, true)
	}
	s.part(w, name+"_bottom", p)
}

// tidyCompactStart begins a compaction of the page's namespace.
func (s *Server) tidyCompactStart(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	server, ns := r.FormValue("server"), r.FormValue("ns")
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	why := ""
	if ns == "" || !namespaceOK(ns) {
		why = "Choose a namespace first."
	} else {
		why = s.startRun(t, runCompact, ns, s.compactRun(t))
	}
	http.Redirect(w, r, tidyURL("/tidy/compact", server, ns, "err", why), http.StatusSeeOther)
}

// namespaceOK reports whether ns can be a namespace's name.
func namespaceOK(ns string) bool {
	if len(ns) == 0 || len(ns) > 64 {
		return false
	}
	for _, c := range ns {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// tidyStop stops the run on a knowledge base, and waits a moment for
// claude to go so the page comes back with the outcome.
func (s *Server) tidyStop(w http.ResponseWriter, r *http.Request) {
	server, ns := r.FormValue("server"), r.FormValue("ns")
	back := "/tidy/compact"
	if r.FormValue("from") == tidyDocuments {
		back = "/tidy/documents"
	}
	if v, ok := s.d.Connection(server); ok {
		if run := s.runOf(v.KB); run != nil && !run.over() {
			run.cancel()
			select {
			case <-run.done:
			case <-time.After(5 * time.Second):
			case <-r.Context().Done():
			}
		}
	}
	http.Redirect(w, r, tidyURL(back, server, ns), http.StatusSeeOther)
}
