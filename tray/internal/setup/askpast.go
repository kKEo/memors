package setup

import (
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
	entries, err := s.asklog.Entries()
	if err != nil {
		s.d.Logf("ask history: %v", err)
		return nil
	}
	var out []pastConv
	for _, c := range asklog.Conversations(entries) {
		if c.KB != kb {
			continue
		}
		p := pastConv{ID: c.ID, When: pastWhen(c.Last(), now), Current: c.ID == current}
		for _, e := range c.Entries {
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
		if p.Title == "" { // only write-ups were kept of it
			p.Title = pastTitle(c.Entries[0].Question)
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
		if len(history) > maxHistory {
			history = history[len(history)-maxHistory:]
		}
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
	ex := exchange{Exchange: ask.Exchange{Question: e.Question}, ID: e.ID, Err: e.Error, Turns: e.Turns,
		Took: (time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second).String()}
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
		ex.Steps = append(ex.Steps, step{Tool: st.Tool, Detail: st.Detail})
	}
	fill(&ex, server, e.Answer, e.Titles)
	return ex
}
