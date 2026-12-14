package setup

import (
	"context"
	"errors"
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
	pick    *amaPick  // the Ask Me Anything window's sources for the next question; nil until it picks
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
	// Pick is the sources an Ask Me Anything question went to; nil in
	// the Ask window.
	Pick *amaPick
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

// step is one call to a knowledge-base tool, or, in the Ask Me Anything
// window, a web tool.
type step struct {
	Tool, Detail string
	// Where names the knowledge base the tool went to, in the Ask Me
	// Anything window, or is ask.WebSource; empty in the Ask window.
	Where string
}

// Verb says what the step does; Detail, when there is one, follows it.
func (s step) Verb() string {
	kb := "the knowledge base"
	if s.Where != "" && s.Where != ask.WebSource {
		kb = s.Where
	}
	switch s.Tool {
	case "WebSearch":
		if s.Detail == "" {
			return "Searching the web"
		}
		return "Searching the web for"
	case "WebFetch":
		if s.Detail == "" {
			return "Reading a web page"
		}
		return "Reading"
	case "search":
		switch {
		case s.Detail == "":
			return "Searching " + kb
		case s.Where != "":
			return "Searching " + kb + " for"
		}
		return "Searching for"
	case "read":
		switch {
		case s.Detail == "" && s.Where != "":
			return "Reading a memory in " + kb
		case s.Detail == "":
			return "Reading a memory"
		case s.Where != "":
			return "Reading in " + kb
		}
		return "Reading"
	case "explore":
		switch {
		case s.Detail == "" && s.Where != "":
			return "Exploring connections in " + kb
		case s.Detail == "":
			return "Exploring connections"
		case s.Where != "":
			return "Exploring in " + kb
		}
		return "Exploring"
	case "status":
		return "Checking what " + kb + " holds"
	case "compact":
		return "Looking for what needs writing"
	case "submit":
		return "Submitting"
	case "ingest":
		if s.Detail == "" {
			return "Storing a note"
		}
		return "Storing"
	case "remember":
		if s.Detail == "" {
			return "Recording a fact"
		}
		return "Recording"
	case markRound, markNote, markFile:
		return ""
	}
	return "Using " + s.Tool
}

// The marks are not tool calls but what a Tidy run says about itself,
// shown in the same list: the start of a round, a remark, a file stored.
const (
	markRound = "#round"
	markNote  = "#note"
	markFile  = "#file"
)

// Mark reports whether the step is a remark of the run, not a tool call.
func (s step) Mark() bool { return strings.HasPrefix(s.Tool, "#") }

// Quoted reports whether Detail is words (a search), not an address.
func (s step) Quoted() bool {
	return s.Tool == "search" || s.Tool == "remember" || s.Tool == "WebSearch"
}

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
	pick    *amaPick // the sources of an Ask Me Anything question
	stream           // what claude has done so far; done closes once the exchange is in the history
}

// target is where a window's questions go: one server's knowledge base
// (the Ask window), or the sources of an Ask Me Anything question.
type target struct {
	key  string // the conversation's key in Server.asks
	kb   string // the knowledge base, for the record; empty for Ask Me Anything
	what string // names the run in the log
	ask  func(ctx context.Context, question string, history []ask.Exchange, progress func(ask.Event)) (ask.Answer, error)
	// link is the link that shows a cited memo:// address, given the
	// knowledge base each address came from (ask.Answer.Origins); "" for
	// none.
	link func(uri string, origins map[string]string) string
	// where names an event's Source in the steps; nil when events have
	// none.
	where func(source string) string
	pick  *amaPick
	web   bool // the answer's web links are listed with its sources
}

// askTarget is the Ask window of server, which v describes.
func (s *Server) askTarget(server string, v menu.ServerView) target {
	srv := ask.Server{URL: v.URL, Auth: v.Auth, TokenFile: v.TokenFile, DefaultTokenFile: filepath.Join(s.d.Home, "http-token"), MTLS: v.MTLS}
	return target{
		key: server, kb: v.KB, what: "ask " + srv.URL,
		ask: func(ctx context.Context, q string, h []ask.Exchange, progress func(ask.Event)) (ask.Answer, error) {
			return s.d.Ask(ctx, srv, q, h, progress)
		},
		link: func(uri string, _ map[string]string) string { return memoLink(server, uri) },
	}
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
		if !s.follow(w, r, &lt.stream) {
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
		s.begin(s.askTarget(server, v), r.PostForm.Get("question"), nil, false)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// askRetry asks the newest question again, in place of what came of it:
// after a failure or a stop, or for another answer.
func (s *Server) askRetry(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	if v, ok := s.askFor(server); ok {
		s.begin(s.askTarget(server, v), "", nil, true)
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
		s.begin(s.askTarget(server, v), "", &sum, false)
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
		s.begin(s.askTarget(server, v), "", &sum, true)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// begin starts a question, unless one is being answered. With sum it is a
// write-up of the conversation so far instead. With again it is the newest
// exchange's question or write-up, which it replaces; with again and sum
// too, the newest exchange is a write-up that sum writes again, revising
// it when sum.Revise says so.
func (s *Server) begin(t target, question string, sum *ask.Summary, again bool) {
	s.mu.Lock()
	c := s.conv(t.key)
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
	lt := &liveTurn{question: question, kb: t.kb, started: now, id: asklog.NewID(now), conv: c.id, stream: newStream(cancel), summary: sum, pick: t.pick}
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
	go s.answer(ctx, t, c, lt, history)
}

func (s *Server) answer(ctx context.Context, t target, c *conversation, lt *liveTurn, history []ask.Exchange) {
	defer lt.cancel()
	progress := func(e ask.Event) {
		if t.where != nil && e.Source != "" {
			e.Source = t.where(e.Source)
		}
		s.push(&lt.stream, e)
	}
	var a ask.Answer
	var err error
	if lt.summary != nil {
		a, err = s.d.Summarize(ctx, *lt.summary, history, progress)
		a.Titles = lt.titles // a write-up cites what the answers cited
	} else {
		a, err = t.ask(ctx, lt.question, history, progress)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(lt.done)
	ex := exchange{Exchange: ask.Exchange{Question: lt.question}, ID: lt.id, Summary: lt.summary, Pick: lt.pick}
	text := ""
	for _, e := range lt.events {
		if e.Tool != "" {
			ex.Steps = append(ex.Steps, step{Tool: e.Tool, Detail: e.Detail, Where: e.Source})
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
		fillWith(&ex, a.Text, a.Titles, func(uri string) string { return t.link(uri, a.Origins) }, t.web)
	case errors.Is(err, ask.ErrStopped):
		ex.Stopped = true
		fillWith(&ex, strings.TrimSpace(text), nil, func(uri string) string { return t.link(uri, nil) }, t.web) // what there was of the answer
	default:
		if lt.summary != nil {
			s.d.Logf("summarize (%s): %v", t.what, err)
		} else {
			s.d.Logf("%s: %v", t.what, err)
		}
		ex.Err = err.Error()
	}
	// The record keeps every question, also one whose conversation was
	// cleared while claude worked: it was asked, and it cost what it cost.
	if err := s.asklog.Append(logEntry(t.key, lt, ex, a)); err != nil {
		s.d.Logf("ask history: %v", err)
	}
	if s.asks[t.key] != c || c.live != lt { // cleared meanwhile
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
		Outcome: asklog.Answered, Error: ex.Err,
	}
	fillRun(&e, run)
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
	for _, st := range ex.Steps {
		e.Steps = append(e.Steps, asklog.Step{Tool: st.Tool, Detail: st.Detail, Source: st.Where})
	}
	if lt.pick != nil {
		e.AMA, e.Server, e.Sources = true, "", lt.pick.sources()
		if len(run.Origins) > 0 {
			e.Origins = run.Origins
		}
	}
	return e
}

// fillRun puts what claude reported of a run into its record: the titles
// it saw, the time, tokens and cost it took, and how it was run.
func fillRun(e *asklog.Entry, run ask.Answer) {
	e.Titles = run.Titles
	e.Turns, e.DurationMS = run.Turns, run.Took.Milliseconds()
	e.InputTokens, e.OutputTokens = run.Usage.Input, run.Usage.Output
	e.CacheReadTokens, e.CacheWriteTokens = run.Usage.CacheRead, run.Usage.CacheWrite
	e.ThinkingTokens, e.Models = run.Usage.Details.Thinking, run.Models
	e.APIDurationMS, e.SessionID, e.StopReason = run.APITook.Milliseconds(), run.SessionID, run.StopReason
	e.Auth, e.Model, e.Effort, e.MaxTurns = run.Auth, run.Model, run.Effort, run.MaxTurns
	e.TimeoutSeconds, e.MaxBudgetUSD, e.Instructions = int(run.Timeout/time.Second), run.MaxBudgetUSD, run.Instructions
	for _, m := range run.PerModel {
		e.PerModel = append(e.PerModel, asklog.ModelUse{Model: m.Model, InputTokens: m.Input, OutputTokens: m.Output,
			CacheReadTokens: m.CacheRead, CacheWriteTokens: m.CacheWrite, CostUSD: m.Cost})
	}
	if run.CostKnown {
		cost := run.Cost
		e.CostUSD = &cost
	}
}

// fill renders an answer and lists the memories it cites, each linked to
// its page on the server.
func fill(ex *exchange, server, text string, titles map[string]string) {
	fillWith(ex, text, titles, func(uri string) string { return memoLink(server, uri) }, false)
}

// fillWith renders an answer and lists the memories it cites, each with
// the link href gives it (none when href gives ""), and, with web, the web
// pages it links to.
func fillWith(ex *exchange, text string, titles map[string]string, href func(uri string) string, web bool) {
	if text == "" {
		return
	}
	ex.Answer, ex.HTML = text, memomd.Render(text, href)
	for _, uri := range memomd.URIs(text) {
		if h := href(uri); h != "" {
			ex.Sources = append(ex.Sources, source{URI: uri, Title: titles[uri], Href: h})
		}
	}
	if web {
		for _, u := range webLinks(text) {
			ex.Sources = append(ex.Sources, source{URI: u, Title: webTitle(u), Href: u})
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
	s.stopConv(r, server)
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// stopConv stops the question the conversation at key is answering, and
// waits a moment for claude to go.
func (s *Server) stopConv(r *http.Request, key string) {
	s.mu.Lock()
	var lt *liveTurn
	if c := s.asks[key]; c != nil {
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
}

// askClear forgets the conversation, and stops the question being
// answered.
func (s *Server) askClear(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	s.clearConv(server)
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// clearConv forgets the conversation at key, and stops the question it is
// answering.
func (s *Server) clearConv(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.asks[key]; c != nil && c.live != nil {
		c.live.cancel()
	}
	delete(s.asks, key)
}

// askCopy puts one answer on the clipboard, and comes back to it.
func (s *Server) askCopy(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	v := url.Values{"server": {server}}
	back := "/ask?" + v.Encode()
	if i, ok := s.copyAnswer(server, r.FormValue("n")); ok {
		v.Set("copied", strconv.Itoa(i))
		back = "/ask?" + v.Encode() + "#m" + strconv.Itoa(i) // back to the buttons, not the top of the answer
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// copyAnswer puts the n-th answer of the conversation at key on the
// clipboard; it reports the answer's number and whether it was copied.
func (s *Server) copyAnswer(key, n string) (int, bool) {
	i, err := parseIndex(n)
	s.mu.Lock()
	c := s.conv(key)
	text := ""
	if err == nil && i >= 1 && i <= len(c.history) {
		text = c.history[i-1].Answer
	}
	s.mu.Unlock()
	if text == "" {
		return 0, false
	}
	if err := s.d.Copy(text); err != nil {
		s.d.Logf("copy: %v", err)
		return 0, false
	}
	return i, true
}

// parseIndex reads a 1-based answer number.
func parseIndex(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err == nil && n < 1 {
		err = strconv.ErrRange
	}
	return n, err
}
