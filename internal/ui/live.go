package ui

import (
	"cmp"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/internal/kb"
	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/internal/obs"
)

// Option configures New.
type Option func(*Server)

// WithLive attaches the in-memory state of the MCP server hosting this UI
// (memors-mcp serve --http). Without it the UI reads the file alone and has
// no /live page.
func WithLive(src live.Source) Option { return func(s *Server) { s.live = src } }

// WithRegistry sets where live counters are read from (default obs.Default()).
func WithRegistry(r *obs.Registry) Option { return func(s *Server) { s.registry = r } }

// ToolStat is one tool's calls since the server started.
type ToolStat struct {
	Tool        string
	Calls       int
	Errors      int
	P50, P95    float64 // milliseconds; NaN when nothing was timed
	InputNeeded int
}

// IngestStat is ingest throughput since the server started.
type IngestStat struct {
	New, Revision, Dedup, Error int
	Chunks, Vectors             int
	P50, P95                    float64 // milliseconds
}

// liveRefresh is how often the Live page reloads, in seconds.
const liveRefresh = 5

// Notice is one thing on the Live page that needs a person's attention.
type Notice struct {
	Text string
	Href string // where to look; empty for none
	Link string // the link's words
}

type liveData struct {
	Snap      live.Snapshot
	Now       time.Time
	Connected int // sessions the server still holds, or that hold their event stream
	Streaming int // sessions holding their event stream
	Left      int // sessions closed, still listed
	Tools     []ToolStat
	Busiest   int // calls of the most used tool: the scale of the bars
	Ingest    IngestStat
	Status    *kb.Status // nil when the file could not be read
	Details   bool       // the technical tables are shown
	Headline  string
	Notices   []Notice
	// Links that flip one switch and keep the other.
	PauseHref, ResumeHref, DetailsHref, PlainHref string
}

func (s *Server) livePage(w http.ResponseWriter, r *http.Request) {
	snap := s.live.Live()
	now := time.Now()
	tools, ingest := liveStats(s.registry.Snapshot(r.Context()))
	d := liveData{Snap: snap, Now: now, Tools: tools, Ingest: ingest, Details: r.URL.Query().Get("details") == "1"}
	for _, ss := range snap.Sessions {
		switch {
		case ss.Stream || ss.Open:
			d.Connected++
		default:
			d.Left++
		}
		if ss.Stream {
			d.Streaming++
		}
	}
	failed := 0
	for _, t := range tools {
		d.Busiest = max(d.Busiest, t.Calls)
		failed += t.Errors
	}
	// The overview still renders when the file cannot be read: it then
	// leaves the knowledge-base section out.
	if st, err := s.store.Status(r.Context()); err == nil {
		d.Status = st
	}
	d.Headline = liveHeadline(now.Sub(snap.Started), d.Connected, len(snap.InFlight))
	if snap.Model == "" {
		d.Notices = append(d.Notices, Notice{Text: "No embedding model is set up, so search matches words only."})
	}
	if ingest.Error > 0 {
		d.Notices = append(d.Notices, Notice{Text: plural(ingest.Error, "document") + " could not be added.", Href: "/ingest", Link: "See what went wrong"})
	}
	if failed > 0 {
		d.Notices = append(d.Notices, Notice{Text: plural(failed, "request") + " from agents failed.", Href: "/log", Link: "Open the log"})
	}
	paused := r.URL.Query().Get("refresh") == "off"
	d.PauseHref, d.ResumeHref = liveHref(true, d.Details), liveHref(false, d.Details)
	d.DetailsHref, d.PlainHref = liveHref(paused, true), liveHref(paused, false)
	s.renderPage(w, "live.html", page{Title: "Live", Refresh: refreshFor(r, true, liveRefresh), Data: d})
}

// liveHref is the Live page's address with its two switches set.
func liveHref(paused, details bool) string {
	var q []string
	if paused {
		q = append(q, "refresh=off")
	}
	if details {
		q = append(q, "details=1")
	}
	if len(q) == 0 {
		return "/live"
	}
	return "/live?" + strings.Join(q, "&")
}

// liveHeadline says the server's state in one sentence.
func liveHeadline(up time.Duration, agents, tasks int) string {
	who := "No agents are connected"
	switch {
	case agents == 1:
		who = "1 agent is connected"
	case agents > 1:
		who = strconv.Itoa(agents) + " agents are connected"
	}
	what := "nothing is in progress"
	switch {
	case tasks == 1:
		what = "1 task is in progress"
	case tasks > 1:
		what = strconv.Itoa(tasks) + " tasks are in progress"
	}
	return "Running for " + spell(up) + ". " + who + " and " + what + "."
}

// plural is "1 document" or "3 documents".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// spell writes a duration in whole words at its largest unit: "12 seconds",
// "3 minutes", "2 hours", "4 days".
func spell(d time.Duration) string {
	switch {
	case d < time.Minute:
		return plural(max(int(d/time.Second), 0), "second")
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour")
	default:
		return plural(int(d/(24*time.Hour)), "day")
	}
}

// ago writes how long ago something happened, coarsely: "just now",
// "3 min ago", "2 h ago", "yesterday", "4 days ago".
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " h ago"
	case d < 48*time.Hour:
		return "yesterday"
	default:
		return strconv.Itoa(int(d/(24*time.Hour))) + " days ago"
	}
}

// took writes a response time given in milliseconds for a reader: "12 ms",
// "1.4 s", or a dash when nothing was timed.
func took(ms float64) string {
	switch {
	case math.IsNaN(ms):
		return "—"
	case ms < 1:
		return "under 1 ms"
	case ms < 1000:
		return strconv.Itoa(int(math.Round(ms))) + " ms"
	default:
		return strconv.FormatFloat(ms/1000, 'f', 1, 64) + " s"
	}
}

// clientNames are the agents' names as people know them, by the name the
// client sends in ClientInfo. A name not listed is shown as sent.
var clientNames = map[string]string{
	"claude-code":      "Claude Code",
	"claude-ai":        "Claude",
	"claude-desktop":   "Claude Desktop",
	"codex":            "Codex",
	"codex-mcp-client": "Codex",
	"cursor":           "Cursor",
	"cursor-vscode":    "Cursor",
	"windsurf":         "Windsurf",
	"gemini-cli":       "Gemini CLI",
	"memors-tray":      "MemoRS Tray",
}

func clientName(name string) string {
	if n, ok := clientNames[strings.ToLower(strings.TrimSpace(name))]; ok {
		return n
	}
	if strings.TrimSpace(name) == "" {
		return "Unnamed agent"
	}
	return name
}

// toolWords say what each MCP tool does, for people who never read the
// tool list: what an agent did (past) and what it is doing (now).
var toolWords = map[string][2]string{
	"search":   {"looked something up", "is searching"},
	"read":     {"opened a document or fact", "is reading"},
	"ingest":   {"added documents", "is adding documents"},
	"remember": {"saved a fact", "is saving a fact"},
	"forget":   {"retired a document or fact", "is retiring a record"},
	"promote":  {"asked to trust a record more", "is asking to trust a record more"},
	"explore":  {"followed how things connect", "is following how things connect"},
	"compact":  {"looked for tidying work", "is looking for tidying work"},
	"submit":   {"handed in a page or a decision", "is handing in a page or a decision"},
	"status":   {"checked the knowledge base", "is checking the knowledge base"},
}

// toolDid is what a tool's calls did, in plain words; empty when unknown.
func toolDid(tool string) string { return toolWords[tool][0] }

// toolDoing is what a running call is doing: "is searching".
func toolDoing(tool string) string {
	if w := toolWords[tool][1]; w != "" {
		return w
	}
	return "is running " + tool
}

// liveJSON serves the live snapshot to companion apps (memors-tray): who is
// connected and what is running, in the versioned shape of live.Schema.
// Session ids appear only as their hashed handles.
func (s *Server) liveJSON(w http.ResponseWriter, _ *http.Request) {
	snap := s.live.Live()
	snap.Schema = live.Schema
	if snap.Sessions == nil {
		snap.Sessions = []live.Session{}
	}
	if snap.InFlight == nil {
		snap.InFlight = []live.Call{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(snap)
}

// liveStats folds the process's counters into per-tool and ingest rows.
func liveStats(snap obs.Snapshot) ([]ToolStat, IngestStat) {
	byTool := map[string]*ToolStat{}
	tool := func(name string) *ToolStat {
		t := byTool[name]
		if t == nil {
			t = &ToolStat{Tool: name, P50: math.NaN(), P95: math.NaN()}
			byTool[name] = t
		}
		return t
	}
	var ing IngestStat
	ing.P50, ing.P95 = math.NaN(), math.NaN()
	for _, f := range snap.Families {
		for _, se := range f.Series {
			switch f.Name {
			case "memors_mcp_tool_calls_total":
				t := tool(label(se, "tool"))
				t.Calls += int(se.Value)
				switch label(se, "outcome") {
				case "error", "tool_error":
					t.Errors += int(se.Value)
				case "input_required":
					t.InputNeeded += int(se.Value)
				}
			case "memors_mcp_tool_call_duration_seconds":
				t := tool(label(se, "tool"))
				t.P50, t.P95 = 1000*quantile(se.Buckets, 0.5), 1000*quantile(se.Buckets, 0.95)
			case "memors_store_ingests_total":
				n := int(se.Value)
				switch label(se, "outcome") {
				case "new":
					ing.New += n
				case "revision":
					ing.Revision += n
				case "dedup":
					ing.Dedup += n
				case "error":
					ing.Error += n
				}
			case "memors_store_chunks_written_total":
				ing.Chunks += int(se.Value)
			case "memors_store_vectors_stored_total":
				ing.Vectors += int(se.Value)
			case "memors_store_ingest_duration_seconds":
				ing.P50, ing.P95 = 1000*quantile(se.Buckets, 0.5), 1000*quantile(se.Buckets, 0.95)
			}
		}
	}
	out := make([]ToolStat, 0, len(byTool))
	for _, t := range byTool {
		if t.Calls > 0 {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b ToolStat) int { return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Tool, b.Tool)) })
	return out, ing
}

func label(se obs.Series, name string) string {
	for _, l := range se.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

// quantile estimates q from cumulative buckets the way Prometheus'
// histogram_quantile does: linear inside the bucket that crosses the rank.
// NaN when the histogram is empty; the last finite bound when the rank
// falls in +Inf.
func quantile(buckets []obs.Bucket, q float64) float64 {
	if len(buckets) == 0 {
		return math.NaN()
	}
	total := buckets[len(buckets)-1].Count
	if total == 0 {
		return math.NaN()
	}
	rank := q * float64(total)
	prevLe, prevCount := 0.0, uint64(0)
	for _, b := range buckets {
		if float64(b.Count) >= rank {
			if math.IsInf(b.Le, 1) {
				return prevLe
			}
			if b.Count == prevCount {
				return b.Le
			}
			return prevLe + (b.Le-prevLe)*(rank-float64(prevCount))/float64(b.Count-prevCount)
		}
		prevLe, prevCount = b.Le, b.Count
	}
	return prevLe
}
