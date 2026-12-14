package setup

import (
	"context"
	"html"
	"io"
	"net/http"
	"strings"

	"github.com/kKEo/memors/tray/internal/ask"
)

// A page with no script shows work in progress by not finishing its
// response: it is sent as far as the work has come, then each thing that
// happens is appended as it happens, then the rest of the page. A stream
// is the work's side of that: what has happened so far, and the signals
// that more has, or that it is over. The Ask page follows an answer this
// way, and the Tidy pages a run.

// stream is what work in the background has done so far. Its fields are
// guarded by Server.mu, the channels aside.
type stream struct {
	cancel  context.CancelFunc
	events  []ask.Event
	changed chan struct{} // closed, and replaced, at every event
	done    chan struct{} // closed once the work is over and its result is in place
}

// newStream is a stream for work that cancel stops.
func newStream(cancel context.CancelFunc) stream {
	return stream{cancel: cancel, changed: make(chan struct{}), done: make(chan struct{})}
}

// push adds one event and wakes the pages that follow the stream. Text
// beyond maxEvents is dropped; what a tool did is always kept.
func (s *Server) push(st *stream, e ask.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(st.events) >= maxEvents && e.Tool == "" {
		return
	}
	st.events = append(st.events, e)
	close(st.changed)
	st.changed = make(chan struct{})
}

// over reports whether the work is over.
func (st *stream) over() bool {
	select {
	case <-st.done:
		return true
	default:
		return false
	}
}

// follow appends what happens on st to the page as it happens, and returns
// once the work is over; false when the window stopped reading. Tool calls
// are written as steps and text as a draft.
func (s *Server) follow(w http.ResponseWriter, r *http.Request, st *stream) bool {
	rc := http.NewResponseController(w)
	next, draft := 0, false
	for {
		s.mu.Lock()
		events := st.events[next:]
		changed := st.changed
		s.mu.Unlock()
		next += len(events)
		var b strings.Builder
		for _, e := range events {
			if e.Tool != "" {
				if draft {
					b.WriteString("</div>\n")
					draft = false
				}
				writeStep(&b, step{Tool: e.Tool, Detail: e.Detail, Where: e.Source})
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
		case <-st.done:
			s.mu.Lock()
			rest := len(st.events) - next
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
		case <-st.done:
		case <-r.Context().Done():
			return false
		}
	}
}

func writeStep(b *strings.Builder, st step) {
	class := "step"
	if st.Mark() {
		class = "step milestone"
	}
	b.WriteString(`<div class="` + class + `"><span>` + html.EscapeString(st.Verb()))
	if st.Detail != "" {
		tag := "b"
		if st.Quoted() {
			tag = "q"
		}
		b.WriteString(" <" + tag + ` class="what">` + html.EscapeString(st.Detail) + "</" + tag + ">")
	}
	b.WriteString("</span></div>\n")
}
