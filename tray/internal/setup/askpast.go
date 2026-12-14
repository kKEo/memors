package setup

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
)

// The Ask window's left pane lists the conversations held with its
// knowledge base, from the record on disk (package asklog), the one asked
// something most recently first, each with the summaries and articles
// written of it. Choosing one makes it the window's conversation again, so
// it can be carried on, asked again or written up; the conversation it
// takes the place of stays in the pane, as everything asked is on disk.

// maxPast bounds the conversations the pane lists.
const maxPast = 50

// maxTitle bounds, in characters, what the pane shows of a first question.
const maxTitle = 80

// pastConv is one conversation in the pane.
type pastConv struct {
	ID, Title, When string
	Count           int  // the questions asked in it
	Current         bool // it is the window's conversation
	Writeups        []pastWriteup
}

// pastWriteup is a summary or an article written of a conversation.
type pastWriteup struct {
	Label, When, Entry string
}

// past lists kb's conversations for the pane; current is the window's.
func (s *Server) past(kb, current string, now time.Time) []pastConv {
	return s.pastWhere(func(c asklog.Conversation) bool { return c.KB == kb && !c.Entries[0].AMA }, current, now)
}

// pastWhere lists the conversations mine says belong in the pane.
func (s *Server) pastWhere(mine func(asklog.Conversation) bool, current string, now time.Time) []pastConv {
	entries, err := s.asklog.Entries()
	if err != nil {
		s.d.Logf("ask history: %v", err)
		return nil
	}
	var out []pastConv
	for _, c := range asklog.Conversations(entries) {
		if !mine(c) {
			continue
		}
		p := pastConv{ID: c.ID, When: pastWhen(c.Last(), now), Current: c.ID == current}
		carried := ""
		for _, e := range c.Entries {
			if e.Kind == asklog.KindCarried {
				carried = e.Question
				continue
			}
			if e.Kind == asklog.KindSummary {
				if e.Outcome == asklog.Answered && e.Answer != "" {
					label := "Summary"
					if e.Style == ask.Article {
						label = "Article"
					}
					p.Writeups = append(p.Writeups, pastWriteup{Label: label, When: pastWhen(e.Time, now), Entry: e.ID})
				}
				continue
			}
			p.Count++
			if p.Title == "" {
				p.Title = pastTitle(e.Question)
			}
		}
		if p.Title == "" { // begun from a write-up, or only write-ups were kept of it
			p.Title = pastTitle(cmp.Or(carried, c.Entries[0].Question))
		}
		out = append(out, p)
		if len(out) == maxPast {
			break
		}
	}
	return out
}

// pastTitle is the first line of a question, cut short.
func pastTitle(q string) string {
	q, _, _ = strings.Cut(strings.TrimSpace(q), "\n")
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) > maxTitle {
		q = strings.TrimSpace(string([]rune(q)[:maxTitle-1])) + "…"
	}
	return q
}

// pastWhen says when t was: the time today, "Yesterday", the day this
// year, the date before.
func pastWhen(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return t.Format("15:04")
	case !t.Before(today.AddDate(0, 0, -1)):
		return "Yesterday"
	case t.Year() == now.Year():
		return t.Format("2 Jan")
	}
	return t.Format("2 Jan 2006")
}

// askResume makes a conversation from the record the window's
// conversation, and goes to it, or to one of its write-ups. Nothing is
// resumed while a question is being answered.
func (s *Server) askResume(w http.ResponseWriter, r *http.Request) {
	server, id, at := r.FormValue("server"), r.FormValue("conversation"), r.FormValue("at")
	back := askURL(server)
	v, ok := s.askFor(server)
	if !ok || id == "" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	s.mu.Lock()
	c := s.conv(server)
	busy, current := c.live != nil, c.id == id
	s.mu.Unlock()
	if busy {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	var history []exchange
	if !current {
		entries, err := s.asklog.Entries()
		if err != nil {
			s.d.Logf("ask history: %v", err)
		}
		for _, conv := range asklog.Conversations(entries) {
			if conv.ID == id && conv.KB == v.KB {
				for _, e := range conv.Entries {
					history = append(history, exchangeOf(server, e))
				}
				break
			}
		}
		if len(history) == 0 {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		history = trimHistory(history)
	}
	s.mu.Lock()
	c = s.conv(server)
	if c.live == nil && !current {
		c = &conversation{id: id, history: history}
		s.asks[server] = c
	}
	n := 0
	if c.id == id && at != "" {
		for i, e := range c.history {
			if e.ID == at {
				n = i + 1
			}
		}
	}
	s.mu.Unlock()
	if n > 0 {
		back += "#t" + strconv.Itoa(n)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// exchangeOf is an exchange as the record keeps it, shown in server's
// window.
func exchangeOf(server string, e asklog.Entry) exchange {
	return exchangeWith(e, func(uri string) string { return memoLink(server, uri) }, false)
}

// exchangeWith is an exchange as the record keeps it, each memory it cites
// linked as href says, and with web, the web pages it links to listed too.
func exchangeWith(e asklog.Entry, href func(uri string) string, web bool) exchange {
	ex := exchange{Exchange: ask.Exchange{Question: e.Question}, ID: e.ID, Err: e.Error, Turns: e.Turns,
		Took: (time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second).String()}
	ex.Carried = e.Kind == asklog.KindCarried
	if e.Kind == asklog.KindSummary {
		sum := ask.Summary{Style: e.Style, Details: e.Details}.Normal()
		ex.Summary = &sum
	}
	switch e.Outcome {
	case asklog.Stopped:
		ex.Stopped = true
	case asklog.Failed:
		if ex.Err == "" {
			ex.Err = "it failed"
		}
	}
	if e.CostUSD != nil {
		ex.Cost = money(*e.CostUSD)
	}
	for _, st := range e.Steps {
		ex.Steps = append(ex.Steps, step{Tool: st.Tool, Detail: st.Detail, Where: st.Source})
	}
	fillWith(&ex, e.Answer, e.Titles, href, web)
	return ex
}

// askCarry begins a new conversation from one of the window's write-ups:
// the write-up comes first in it, as the context of what is asked next, as
// if it had been answered there. The record keeps it, so the conversation
// can be resumed like any other; the one it came from stays in the pane.
func (s *Server) askCarry(w http.ResponseWriter, r *http.Request) {
	server := r.FormValue("server")
	v, ok := s.askFor(server)
	i, err := parseIndex(r.FormValue("n"))
	if !ok || err != nil {
		http.Redirect(w, r, askURL(server), http.StatusSeeOther)
		return
	}
	s.mu.Lock()
	c := s.conv(server)
	if c.live != nil || i > len(c.history) || c.history[i-1].Summary == nil || !c.history[i-1].Answered() {
		s.mu.Unlock()
		http.Redirect(w, r, askURL(server), http.StatusSeeOther)
		return
	}
	src := c.history[i-1]
	question := carriedQuestion(src.Summary.Style, carriedTitle(c.history))
	now := time.Now()
	ex := exchange{Exchange: ask.Exchange{Question: question}, ID: asklog.NewID(now), Carried: true}
	titles := map[string]string{}
	for _, so := range src.Sources {
		if so.Title != "" {
			titles[so.URI] = so.Title
		}
	}
	fill(&ex, server, src.Answer, titles)
	nc := &conversation{id: asklog.NewID(now), history: []exchange{ex}}
	s.asks[server] = nc
	s.mu.Unlock()
	e := asklog.Entry{ID: ex.ID, Time: now, Server: server, KB: v.KB, Conversation: nc.id, Kind: asklog.KindCarried, Style: src.Summary.Style,
		From: src.ID, Question: question, Answer: src.Answer, Outcome: asklog.Answered}
	if len(titles) > 0 {
		e.Titles = titles
	}
	if err := s.asklog.Append(e); err != nil {
		s.d.Logf("ask history: %v", err)
	}
	http.Redirect(w, r, askURL(server), http.StatusSeeOther)
}

// carriedTitle names the conversation a write-up came from: its first
// question, or, for one itself begun from a write-up and asked nothing
// since, what that one was carried from.
func carriedTitle(h []exchange) string {
	for _, e := range h {
		if e.Summary == nil && !e.Carried {
			return pastTitle(e.Question)
		}
	}
	if len(h) > 0 && h[0].Carried {
		if i := strings.Index(h[0].Question, "“"); i >= 0 {
			return strings.TrimSuffix(h[0].Question[i+len("“"):], "”")
		}
	}
	return ""
}

// carriedQuestion is what a conversation begun from a write-up shows in
// place of its first question, and hands claude as such.
func carriedQuestion(style, title string) string {
	what := "a summary"
	if style == ask.Article {
		what = "an article"
	}
	if title == "" {
		return "Carried on from " + what + " of an earlier conversation"
	}
	return "Carried on from " + what + " of the conversation “" + title + "”"
}
