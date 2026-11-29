package setup

import (
	"context"
	"errors"
	"html"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/internal/memomd"
	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/menu"
)

// The Ask page is a conversation with one running server's knowledge base.
// Each question runs Claude Code headless with only that server's MCP
// attached (package ask). The page has no script, so a question that is
// being answered is shown by not finishing the response: the page is sent
// as far as the question, then each thing claude does is appended as it
// happens, then the answer, then the box for the next question. Reloading
// meanwhile replays what has happened and carries on. The conversation
// lives in memory, per server, until the window clears it or memors-tray
// quits. Every question is also written to the record on disk (package
// asklog), which the Ask history page shows (asklog.go).

// maxHistory bounds the exchanges kept, and handed to claude as context.
const maxHistory = 8

// maxQuestion bounds one question, in bytes.
const maxQuestion = 4000

// maxEvents bounds what is kept of one answer in the making.
const maxEvents = 4000

// conversation is one server's Ask window.
type conversation struct {
	id      string // in the record on disk, which keeps it after the window forgets it
	history []exchange
	live    *liveTurn // the question claude is answering now
}

// exchange is a question and what came of it: an answer, a failure, or
// what there was when it was stopped.
type exchange struct {
	ask.Exchange               // Answer is markdown, as claude wrote it
	ID           string        // its entry in the record on disk
	HTML         template.HTML // the answer, rendered
	Sources      []source      // the memories the answer cites
	Steps        []step        // what claude did in the knowledge base
	Took         string
	Turns        int
	Cost         string // what claude reported it cost; empty when it reported nothing
	Err          string // why there is no answer
	Stopped      bool   // stopped from the window; Answer is what there was
	// Summary is set when the exchange is a write-up of the conversation
	// before it, not a question to the knowledge base.
	Summary *ask.Summary
	// Carried is set when the exchange is the write-up of another
	// conversation that this one was begun from; Question then says which.
	Carried bool
}

// Answered reports whether the exchange is context for a follow-up.
func (e exchange) Answered() bool { return e.Err == "" && !e.Stopped }

// Summarizable reports whether the exchange belongs in a write-up of the
// conversation: an answered question, or the write-up the conversation was
// begun from, not an earlier write-up of this one.
func (e exchange) Summarizable() bool { return e.Answered() && e.Summary == nil }

// summaryRequest is what the conversation shows in place of a question
// when a write-up was asked for.
func summaryRequest(sum ask.Summary) string {
	text := "Summarize this conversation."
	switch {
	case sum.Previous != "" && sum.Style == ask.Article:
		text = "Revise the write-up, as an article."
	case sum.Previous != "":
		text = "Revise the write-up, as a summary."
	case sum.Style == ask.Article:
		text = "Write this conversation up as an article."
	}
	if sum.Details != "" {
		text += "\n\n" + sum.Details
	}
	return text
}

// source is a memory an answer cites.
type source struct {
	URI, Title, Href string
}

// Label is what the source's link says.
func (s source) Label() string {
	if s.Title != "" {
		return s.Title
	}
	return strings.TrimPrefix(s.URI, "memo://")
}

// step is one call to a knowledge-base tool.
type step struct {
	Tool, Detail string
}

// Verb says what the step does; Detail, when there is one, follows it.
func (s step) Verb() string {
	switch s.Tool {
	case "search":
		if s.Detail == "" {
			return "Searching the knowledge base"
		}
		return "Searching for"
	case "read":
		if s.Detail == "" {
			return "Reading a memory"
		}
		return "Reading"
	case "explore":
		if s.Detail == "" {
			return "Exploring connections"
		}
		return "Exploring"
	case "status":
		return "Checking what the knowledge base holds"
	}
	return "Using " + s.Tool
}

// Quoted reports whether Detail is words (a search), not an address.
func (s step) Quoted() bool { return s.Tool == "search" }

// liveTurn is a question on its way to an answer.
type liveTurn struct {
	question string
	kb       string
	id       string // its entry in the record
	conv     string // the conversation's id
	replaces string // the entry it is asked again in place of
	started  time.Time
	context  int // the earlier exchanges it was asked with
	// summary is set when the turn writes the conversation up; titles then
	// names the memories the summarized answers cite.
	summary *ask.Summary
	titles  map[string]string
	cancel  context.CancelFunc
	events  []ask.Event
	changed chan struct{} // closed, and replaced, at every event
	done    chan struct{} // closed once the exchange is in the history
}

// starters are the questions an empty conversation offers; any knowledge
// base can answer them.
var starters = []string{
	"What is this knowledge base about?",
	"What was added most recently?",
	"Which topics have the most material?",
}

type askData struct {
	Server, KB string
	History    []exchange
	Live       string // the question being answered
	LiveSum    bool   // it is a write-up of the conversation, not a question
	Summaries  bool   // write-ups can be made at all
	Starters   []string
	ClaudeOK   bool
	ClaudeWhy  string
	MTLS       bool
	Copied     int        // 1-based index of the answer just copied
	Model      string     // the model that answers
	Setup      string     // how else Claude Code runs: sign-in, effort
	Past       []pastConv // this knowledge base's conversations, newest first
}

// CanAsk reports whether the page offers the question box.
func (d askData) CanAsk() bool { return d.ClaudeOK && !d.MTLS }

// CanSummarize reports whether the page offers to write the conversation
// up: there is an answer to write up, and nothing is being answered.
func (d askData) CanSummarize() bool {
	if !d.Summaries || !d.CanAsk() || d.Live != "" {
		return false
	}
	for _, e := range d.History {
		if e.Summarizable() && !e.Carried {
			return true
		}
	}
	return false
}

// trimHistory keeps the newest maxHistory exchanges, and the write-up the
// conversation was begun from, which is its ground.
func trimHistory(h []exchange) []exchange {
	if len(h) <= maxHistory {
		return h
	}
	if h[0].Carried {
		return append(h[:1:1], h[len(h)-maxHistory+1:]...)
	}
	return h[len(h)-maxHistory:]
}

// Last is the 1-based index of the newest exchange.
func (d askData) Last() int { return len(d.History) }

// askFor describes server as the Ask page needs it; false when the
// server is not running (any more).
func (s *Server) askFor(server string) (menu.ServerView, bool) {
	if server == "" || s.d.Connection == nil || s.d.Ask == nil {
		return menu.ServerView{}, false
	}
	v, ok := s.d.Connection(server)
	if !ok || v.URL == "" {
		return menu.ServerView{}, false
	}
	return v, true
}

// conv returns server's conversation, creating it. Call with s.mu held.
func (s *Server) conv(server string) *conversation {
	if s.asks == nil {
		s.asks = map[string]*conversation{}
	}
	c := s.asks[server]
	if c == nil {
		c = &conversation{id: asklog.NewID(time.Now())}
		s.asks[server] = c
	}
	return c
}

func askURL(server string) string { return "/ask?" + url.Values{"server": {server}}.Encode() }

func (s *Server) askPage(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	v, ok := s.askFor(server)
	if !ok {
		s.render(w, "ask_gone.html", page{Title: "Ask the knowledge base"})
		return
	}
	d := askData{Server: server, KB: v.KB, MTLS: v.MTLS, Starters: starters, Summaries: s.d.Summarize != nil}
	if copied, err := parseIndex(r.URL.Query().Get("copied")); err == nil {
		d.Copied = copied
	}
	cfg, _, _ := s.loadConfig()
	a := cfg.AskSettings()
	d.Model, d.Setup = a.ModelName(), askSummary(a)
	if s.d.FindClaude != nil {
		if _, err := s.d.FindClaude(cfg.ClaudeBinary); err != nil {
			d.ClaudeWhy = err.Error()
		} else {
			d.ClaudeOK = true
		}
	} else {
		d.ClaudeOK = true
	}
	s.mu.Lock()
	c := s.conv(server)
	lt := c.live
	d.History = append([]exchange(nil), c.history...)
	if lt != nil {
		d.Live, d.LiveSum = lt.question, lt.summary != nil
	}
	current := c.id
	s.mu.Unlock()
	d.Past = s.past(v.KB, current, time.Now())

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	p := page{Title: "Ask " + v.KB, Data: d}
	if !s.part(w, "ask_top", p) {
		return
	}
	if lt != nil {
		if !s.follow(w, r, lt) {
			return // the window went away; claude carries on
		}
		s.mu.Lock()
		d.History, d.Live, d.LiveSum = nil, "", false
		if cur := s.asks[server]; cur == c && c.live != lt && len(c.history) > 0 {
			d.History = append([]exchange(nil), c.history...)
		}
		s.mu.Unlock()
		p.Data = d
		if !s.part(w, "ask_landed", p) {
			return
		}
	}
	s.part(w, "ask_bottom", p)
}

// part writes one piece of the page.
func (s *Server) part(w io.Writer, name string, p page) bool {
	if err := s.tmpl.ExecuteTemplate(w, name, p); err != nil {
		s.d.Logf("render %s: %v", name, err)
		return false
	}
	return true
}

// follow appends what claude does for lt to the page as it happens, and
// returns once the turn is over; false when the window stopped reading.
func (s *Server) follow(w http.ResponseWriter, r *http.Request, lt *liveTurn) bool {
	rc := http.NewResponseController(w)
	next, draft := 0, false
	for {
		s.mu.Lock()
		events := lt.events[next:]
		changed := lt.changed
		s.mu.Unlock()
		next += len(events)
		var b strings.Builder
		for _, e := range events {
			if e.Tool != "" {
				if draft {
					b.WriteString("</div>\n")
					draft = false
				}
				writeStep(&b, step{Tool: e.Tool, Detail: e.Detail})
				continue
			}
			if !draft {
				b.WriteString(`<div class="draft">`)
				draft = true
			}
			b.WriteString(html.EscapeString(e.Text))
		}
		if b.Len() > 0 {
			if _, err := io.WriteString(w, b.String()); err != nil {
				return false
			}
		}
		select {
		case <-lt.done:
			s.mu.Lock()
			rest := len(lt.events) - next
			s.mu.Unlock()
			if rest > 0 {
				continue // write what arrived last, then finish
			}
			if draft {
				if _, err := io.WriteString(w, "</div>\n"); err != nil {
					return false
				}
			}
			return true
		default:
		}
		if err := rc.Flush(); err != nil {
			return false
		}
		select {
		case <-changed:
		case <-lt.done:
		case <-r.Context().Done():
			return false
		}
	}
}

func writeStep(b *strings.Builder, st step) {
	b.WriteString(`<div class="step"><span>` + html.EscapeString(st.Verb()))
	if st.Detail != "" {
		tag := "b"
		if st.Quoted() {
			tag = "q"
		}
		b.WriteString(" <" + tag + ` class="what">` + html.EscapeString(st.Detail) + "</" + tag + ">")
	}
	b.WriteString("</span></div>\n")
}

// askQuestion starts answering one question in the background and sends
// the window back to the page, which follows it until the answer is in.
func (s *Server) askQuestion(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server := r.PostForm.Get("server")
	if v, ok := s.askFor(server); ok {
		s.begin(server, v, r.PostForm.Get("question"), nil, false)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askRetry asks the newest question again, in place of what came of it:
// after a failure or a stop, or for another answer.
func (s *Server) askRetry(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	if v, ok := s.askFor(server); ok {
		s.begin(server, v, "", nil, true)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askSummary starts writing the conversation up, in the style and with the
// details the popup gave, and sends the window back to the page, which
// follows it as it follows an answer.
func (s *Server) askSummary(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server := r.PostForm.Get("server")
	if v, ok := s.askFor(server); ok && s.d.Summarize != nil {
		sum := ask.Summary{Style: r.PostForm.Get("style"), Details: r.PostForm.Get("details")}.Normal()
		s.begin(server, v, "", &sum, false)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askRegenerate writes the newest write-up again, in place of it, in the
// style and with the instructions the popup gave: by revising it, or anew.
func (s *Server) askRegenerate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server := r.PostForm.Get("server")
	if v, ok := s.askFor(server); ok && s.d.Summarize != nil {
		sum := ask.Summary{Style: r.PostForm.Get("style"), Details: r.PostForm.Get("details"), Revise: r.PostForm.Get("from") != "conversation"}
		s.begin(server, v, "", &sum, true)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// begin starts a question, unless one is being answered. With sum it is a
// write-up of the conversation so far instead. With again it is the newest
// exchange's question or write-up, which it replaces; with again and sum
// too, the newest exchange is a write-up that sum writes again, revising
// it when sum.Revise says so.
func (s *Server) begin(server string, v menu.ServerView, question string, sum *ask.Summary, again bool) {
	s.mu.Lock()
	c := s.conv(server)
	if c.live != nil { // one at a time; the page has no question box meanwhile
		s.mu.Unlock()
		return
	}
	var last exchange // the exchange asked again, which is put back if nothing starts
	if again {
		if len(c.history) == 0 {
			s.mu.Unlock()
			return
		}
		last = c.history[len(c.history)-1]
		if last.Carried {
			s.mu.Unlock()
			return
		}
		if (last.Summary != nil || sum != nil) && s.d.Summarize == nil || sum != nil && last.Summary == nil {
			s.mu.Unlock()
			return
		}
		if sum == nil {
			question, sum = last.Question, last.Summary
		} else {
			fresh := sum.Normal()
			fresh.Previous = ""
			if fresh.Revise && last.Answered() {
				fresh.Previous = last.Answer
			} else if fresh.Revise && last.Summary.Previous != "" {
				fresh.Previous = last.Summary.Previous // what the failed revision was to revise
			}
			fresh.Revise = fresh.Previous != ""
			sum = &fresh
		}
		c.history = c.history[:len(c.history)-1]
	}
	if sum != nil {
		question = summaryRequest(*sum)
	}
	question = strings.TrimSpace(question)
	if len(question) > maxQuestion {
		question = strings.ToValidUTF8(question[:maxQuestion], "")
	}
	if question == "" {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	lt := &liveTurn{question: question, kb: v.KB, started: now, id: asklog.NewID(now), conv: c.id, cancel: cancel, changed: make(chan struct{}), done: make(chan struct{}), summary: sum}
	if again {
		lt.replaces = last.ID
	}
	// A question gets every answered exchange as its context, write-ups
	// included; a write-up covers the answered questions only.
	var history []ask.Exchange
	for _, e := range c.history {
		switch {
		case sum == nil && e.Answered():
			history = append(history, e.Exchange)
		case sum != nil && e.Summarizable():
			history = append(history, e.Exchange)
			for _, src := range e.Sources {
				if src.Title != "" {
					if lt.titles == nil {
						lt.titles = map[string]string{}
					}
					lt.titles[src.URI] = src.Title
				}
			}
		}
	}
	if sum != nil && len(history) == 0 { // nothing to write up
		cancel()
		if again {
			c.history = append(c.history, last)
		}
		s.mu.Unlock()
		return
	}
	c.live = lt
	lt.context = len(history)
	s.mu.Unlock()
	srv := ask.Server{URL: v.URL, Auth: v.Auth, TokenFile: v.TokenFile, DefaultTokenFile: filepath.Join(s.d.Home, "http-token"), MTLS: v.MTLS}
	go s.answer(ctx, server, c, lt, srv, history)
}

func (s *Server) answer(ctx context.Context, server string, c *conversation, lt *liveTurn, srv ask.Server, history []ask.Exchange) {
	defer lt.cancel()
	progress := func(e ask.Event) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(lt.events) >= maxEvents && e.Tool == "" {
			return
		}
		lt.events = append(lt.events, e)
		close(lt.changed)
		lt.changed = make(chan struct{})
	}
	var a ask.Answer
	var err error
	if lt.summary != nil {
		a, err = s.d.Summarize(ctx, *lt.summary, history, progress)
		a.Titles = lt.titles // a write-up cites what the answers cited
	} else {
		a, err = s.d.Ask(ctx, srv, lt.question, history, progress)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(lt.done)
	ex := exchange{Exchange: ask.Exchange{Question: lt.question}, ID: lt.id, Summary: lt.summary}
	text := ""
	for _, e := range lt.events {
		if e.Tool != "" {
			ex.Steps = append(ex.Steps, step{Tool: e.Tool, Detail: e.Detail})
			text = ""
		} else {
			text += e.Text
		}
	}
	if a.CostKnown {
		ex.Cost = money(a.Cost)
	}
	switch {
	case err == nil:
		ex.Took, ex.Turns = a.Took.Round(time.Second).String(), a.Turns
		fill(&ex, server, a.Text, a.Titles)
	case errors.Is(err, ask.ErrStopped):
		ex.Stopped = true
		fill(&ex, server, strings.TrimSpace(text), nil) // what there was of the answer
	default:
		if lt.summary != nil {
			s.d.Logf("summarize %s: %v", srv.URL, err)
		} else {
			s.d.Logf("ask %s: %v", srv.URL, err)
		}
		ex.Err = err.Error()
	}
	// The record keeps every question, also one whose conversation was
	// cleared while claude worked: it was asked, and it cost what it cost.
	if err := s.asklog.Append(logEntry(server, lt, ex, a)); err != nil {
		s.d.Logf("ask history: %v", err)
	}
	if s.asks[server] != c || c.live != lt { // cleared meanwhile
		return
	}
	c.live = nil
	c.history = trimHistory(append(c.history, ex))
}

// logEntry is the record of one question: lt as it was asked, ex what
// came of it, run what claude reported.
func logEntry(server string, lt *liveTurn, ex exchange, run ask.Answer) asklog.Entry {
	e := asklog.Entry{
		ID: lt.id, Conversation: lt.conv, Replaces: lt.replaces,
		Time: lt.started, Server: server, KB: lt.kb, Context: lt.context, Question: lt.question, Answer: ex.Answer,
		Outcome: asklog.Answered, Error: ex.Err, Titles: run.Titles,
		Turns: run.Turns, DurationMS: run.Took.Milliseconds(),
		InputTokens: run.Usage.Input, OutputTokens: run.Usage.Output, CacheReadTokens: run.Usage.CacheRead, CacheWriteTokens: run.Usage.CacheWrite,
		ThinkingTokens: run.Usage.Details.Thinking, Models: run.Models,
		APIDurationMS: run.APITook.Milliseconds(), SessionID: run.SessionID, StopReason: run.StopReason,
		Auth: run.Auth, Model: run.Model, Effort: run.Effort, MaxTurns: run.MaxTurns,
		TimeoutSeconds: int(run.Timeout / time.Second), MaxBudgetUSD: run.MaxBudgetUSD, Instructions: run.Instructions,
	}
	for _, m := range run.PerModel {
		e.PerModel = append(e.PerModel, asklog.ModelUse{Model: m.Model, InputTokens: m.Input, OutputTokens: m.Output,
			CacheReadTokens: m.CacheRead, CacheWriteTokens: m.CacheWrite, CostUSD: m.Cost})
	}
	if ex.Summary != nil {
		e.Kind, e.Style, e.Details, e.Revised = asklog.KindSummary, ex.Summary.Style, ex.Summary.Details, ex.Summary.Previous != ""
	}
	switch {
	case ex.Stopped:
		e.Outcome = asklog.Stopped
	case ex.Err != "":
		e.Outcome = asklog.Failed
	}
	if e.DurationMS == 0 { // claude never ran
		e.DurationMS = time.Since(lt.started).Milliseconds()
	}
	if run.CostKnown {
		cost := run.Cost
		e.CostUSD = &cost
	}
	for _, st := range ex.Steps {
		e.Steps = append(e.Steps, asklog.Step{Tool: st.Tool, Detail: st.Detail})
	}
	return e
}

// fill renders an answer and lists the memories it cites, each linked to
// its page on the server.
func fill(ex *exchange, server, text string, titles map[string]string) {
	if text == "" {
		return
	}
	href := func(uri string) string { return memoLink(server, uri) }
	ex.Answer, ex.HTML = text, memomd.Render(text, href)
	for _, uri := range memomd.URIs(text) {
		if h := href(uri); h != "" {
			ex.Sources = append(ex.Sources, source{URI: uri, Title: titles[uri], Href: h})
		}
	}
}

// memoAddr matches the memo:// addresses the server has a page for.
var memoAddr = regexp.MustCompile(`^memo://(doc|chunk|source|fact|entity|page)/([A-Za-z0-9_-]+)$`)

// memoLink is the link that shows a memo:// address in server's own
// window; "" when the server has no page for it.
func memoLink(server, uri string) string {
	if !memoAddr.MatchString(uri) {
		return ""
	}
	return "/ask/open?" + url.Values{"server": {server}, "uri": {uri}}.Encode()
}

// askOpen shows a cited memory in the server's window. It answers with no
// content, so the conversation stays as it is.
func (s *Server) askOpen(w http.ResponseWriter, r *http.Request) {
	server := r.URL.Query().Get("server")
	m := memoAddr.FindStringSubmatch(r.URL.Query().Get("uri"))
	if _, ok := s.askFor(server); ok && m != nil && s.d.OpenMemo != nil {
		s.d.OpenMemo(server, "/"+m[1]+"/"+m[2])
	}
	w.WriteHeader(http.StatusNoContent)
}

// askStop stops the question being answered, and waits a moment for
// claude to go so the page comes back with what there was.
func (s *Server) askStop(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	s.mu.Lock()
	var lt *liveTurn
	if c := s.asks[server]; c != nil {
		lt = c.live
	}
	s.mu.Unlock()
	if lt != nil {
		lt.cancel()
		select {
		case <-lt.done:
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askClear forgets the conversation, and stops the question being
// answered.
func (s *Server) askClear(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	s.mu.Lock()
	if c := s.asks[server]; c != nil && c.live != nil {
		c.live.cancel()
	}
	delete(s.asks, server)
	s.mu.Unlock()
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askCopy puts one answer on the clipboard, and comes back to it.
func (s *Server) askCopy(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	v := url.Values{"server": {server}}
	i, err := parseIndex(r.FormValue("n"))
	s.mu.Lock()
	c := s.conv(server)
	text := ""
	if err == nil && i >= 1 && i <= len(c.history) {
		text = c.history[i-1].Answer
	}
	s.mu.Unlock()
	back := "/ask?" + v.Encode()
	if text != "" {
		if err := s.d.Copy(text); err != nil {
			s.d.Logf("copy: %v", err)
		} else {
			v.Set("copied", strconv.Itoa(i))
			back = "/ask?" + v.Encode() + "#m" + strconv.Itoa(i) // back to the buttons, not the top of the answer
		}
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// parseIndex reads a 1-based answer number.
func parseIndex(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err == nil && n < 1 {
		err = strconv.ErrRange
	}
	return n, err
}
