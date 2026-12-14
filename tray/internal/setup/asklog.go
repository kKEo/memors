package setup

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
)

// The Ask history page shows the record of every question asked through
// Ask the Knowledge Base (package asklog), newest first: what it cost in
// total and by period, and each question with its answer, the lookups
// behind it and what the run took. It can be narrowed to one knowledge
// base and to questions or answers containing some words.

// logPageSize is how many questions one page of the history lists.
const logPageSize = 25

// amaFilter is the knowledge-base filter's value for the questions asked
// in the Ask Me Anything window, which have no knowledge base of their own.
const amaFilter = "*ama"

type askLogData struct {
	Back    string // the server whose Ask window led here, for the way back
	FromAMA bool   // the Ask Me Anything window led here
	AMA     bool   // the record holds Ask Me Anything questions
	Path    string
	KB, Q   string   // the selection
	KBs     []string // the knowledge bases in the record
	Periods []logPeriod
	HasTidy bool // the selection holds rounds of Tidy runs, so their share is shown
	Rows    []logRow
	Matches int // questions in the selection
	Total   int // questions in the record
	Page    int
	Pages   int
	Newer   string // links to the neighbouring pages; empty at an end
	Older   string
	Confirm bool // asking before the record is cleared
	Cleared bool
	Err     string
}

// Narrowed reports whether the page shows less than the whole record.
func (d askLogData) Narrowed() bool { return d.KB != "" || d.Q != "" }

// logPeriod is what the questions of one period cost.
type logPeriod struct {
	Label    string
	Count    int
	Cost     string
	Unpriced int // questions claude reported no cost for
	Tokens   string
	// Tidy is the part of Cost that rounds of Tidy runs took, and Rounds
	// how many of Count they are; both empty when there were none.
	Tidy   string
	Rounds int
}

// logRow is one question of the history.
type logRow struct {
	When, KB string
	Question string
	Outcome  string // "", Failed or Stopped
	Took     string
	Cost     string // "—" when claude reported none
	HTML     template.HTML
	Sources  []source
	Steps    []step
	Err      string
	Facts    []fact // everything the record holds on how it ran
}

// fact is one line of a question's details.
type fact struct{ Label, Value string }

func (s *Server) askLogPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := askLogData{Back: s.backTo(q.Get("server")), FromAMA: q.Get("from") == "ama", Path: s.asklog.Path(), KB: q.Get("kb"), Q: strings.TrimSpace(q.Get("q")),
		Confirm: q.Get("clear") == "1", Cleared: q.Get("cleared") == "1"}
	entries, err := s.asklog.Entries()
	if err != nil {
		d.Err = err.Error()
	}
	entries = slices.DeleteFunc(entries, func(e asklog.Entry) bool { return e.Kind == asklog.KindCarried })
	d.Total = len(entries)
	for _, e := range entries {
		if e.KB != "" && !slices.Contains(d.KBs, e.KB) {
			d.KBs = append(d.KBs, e.KB)
		}
		d.AMA = d.AMA || e.AMA
	}
	slices.Sort(d.KBs)
	if d.KB != "" && d.KB != amaFilter && !slices.Contains(d.KBs, d.KB) {
		d.KBs = append(d.KBs, d.KB) // keep the selection in the list
	}
	needle := strings.ToLower(d.Q)
	var sel []asklog.Entry
	for _, e := range entries {
		if d.KB == amaFilter && !e.AMA || d.KB != "" && d.KB != amaFilter && e.KB != d.KB {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Question), needle) && !strings.Contains(strings.ToLower(e.Answer), needle) {
			continue
		}
		sel = append(sel, e)
	}
	slices.Reverse(sel) // newest first
	d.Matches = len(sel)
	d.Periods = logPeriods(sel, time.Now())
	d.HasTidy = d.Periods[len(d.Periods)-1].Rounds > 0

	d.Pages = max(1, (len(sel)+logPageSize-1)/logPageSize)
	d.Page = 1
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n >= 1 {
		d.Page = min(n, d.Pages)
	}
	link := func(page int) string {
		v := url.Values{}
		from := ""
		if d.FromAMA {
			from = "ama"
		}
		for k, val := range map[string]string{"server": d.Back, "from": from, "kb": d.KB, "q": d.Q} {
			if val != "" {
				v.Set(k, val)
			}
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		return "/ask/log?" + v.Encode()
	}
	if d.Page > 1 {
		d.Newer = link(d.Page - 1)
	}
	if d.Page < d.Pages {
		d.Older = link(d.Page + 1)
	}
	for _, e := range sel[min(len(sel), (d.Page-1)*logPageSize):min(len(sel), d.Page*logPageSize)] {
		d.Rows = append(d.Rows, logRowOf(e))
	}
	s.render(w, "asklog.html", page{Title: "Ask history", Data: d})
}

// logPeriods sums sel over today, the last 7 and 30 days, and all of it.
func logPeriods(sel []asklog.Entry, now time.Time) []logPeriod {
	y, m, day := now.Date()
	today := time.Date(y, m, day, 0, 0, 0, 0, now.Location())
	periods := []struct {
		label string
		from  time.Time
	}{{"Today", today}, {"Last 7 days", today.AddDate(0, 0, -6)}, {"Last 30 days", today.AddDate(0, 0, -29)}, {"All", time.Time{}}}
	out := make([]logPeriod, len(periods))
	for i, p := range periods {
		lp := logPeriod{Label: p.label}
		cost, tidy, tokens := 0.0, 0.0, 0
		for _, e := range sel {
			if e.Time.Before(p.from) {
				continue
			}
			lp.Count++
			if e.Tidy() {
				lp.Rounds++
			}
			if e.CostUSD != nil {
				cost += *e.CostUSD
				if e.Tidy() {
					tidy += *e.CostUSD
				}
			} else {
				lp.Unpriced++
			}
			tokens += e.InputTokens + e.OutputTokens + e.CacheReadTokens + e.CacheWriteTokens
		}
		lp.Cost = money(cost)
		if lp.Rounds > 0 {
			lp.Tidy = money(tidy)
		}
		if tokens > 0 {
			lp.Tokens = thousands(tokens)
		}
		out[i] = lp
	}
	return out
}

func logRowOf(e asklog.Entry) logRow {
	row := logRow{When: e.Time.Local().Format("2 Jan 2006, 15:04"), KB: e.KB, Question: e.Question, Err: e.Error, Cost: "—",
		Took: (time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second).String()}
	switch e.Outcome {
	case asklog.Failed:
		row.Outcome = "Failed"
	case asklog.Stopped:
		row.Outcome = "Stopped"
	}
	if e.CostUSD != nil {
		row.Cost = money(*e.CostUSD)
	}
	var ex exchange
	if e.AMA {
		row.KB = "Ask Me Anything"
		ex = amaExchangeOf(e)
	} else {
		fill(&ex, e.Server, e.Answer, e.Titles)
	}
	row.HTML, row.Sources = ex.HTML, ex.Sources
	for _, st := range e.Steps {
		row.Steps = append(row.Steps, step{Tool: st.Tool, Detail: st.Detail, Where: st.Source})
	}
	row.Facts = logFacts(e)
	return row
}

// logFacts lists everything the record holds on how a question ran,
// leaving out what it does not know.
func logFacts(e asklog.Entry) []fact {
	var out []fact
	add := func(label, value string) {
		if value != "" {
			out = append(out, fact{label, value})
		}
	}
	add("Asked", e.Time.Local().Format("Mon 2 Jan 2006, 15:04:05"))
	add("Knowledge base", e.KB)
	add("Server", e.Server)
	if e.AMA {
		add("Asked in", "Ask Me Anything")
		p := amaPick{Web: slices.Contains(e.Sources, ask.WebSource)}
		for _, l := range e.Sources {
			if l != ask.WebSource {
				p.Labels = append(p.Labels, l)
			}
		}
		add("Sources", p.Describe())
	}
	switch e.Outcome {
	case asklog.Failed:
		add("Outcome", "failed")
	case asklog.Stopped:
		add("Outcome", "stopped from the window")
	default:
		add("Outcome", "answered")
	}
	add("Claude's end", e.StopReason)
	add("Asked of it", e.Details)
	switch {
	case e.Kind == asklog.KindCompact:
		add("Tidy run", "one round of a compaction: Claude Code wrote pages")
	case e.Kind == asklog.KindLearn:
		add("Tidy run", "one round of learning: Claude Code wrote notes and facts from documents")
	case e.Kind == asklog.KindSummary && e.Revised:
		add("Summary", e.Style+", of "+plural(e.Context, "answer")+", revising the one before")
	case e.Kind == asklog.KindSummary:
		add("Summary", e.Style+", of "+plural(e.Context, "answer"))
	case e.Context > 0:
		add("Follow-up", "asked with "+plural(e.Context, "earlier answer"))
	}
	took := (time.Duration(e.DurationMS) * time.Millisecond).Round(100 * time.Millisecond).String()
	if e.APIDurationMS > 0 {
		took += ", " + (time.Duration(e.APIDurationMS) * time.Millisecond).Round(100*time.Millisecond).String() + " of it waiting for the model"
	}
	add("Took", took)
	if e.Turns > 0 {
		add("Steps", plural(e.Turns, "step")+", "+plural(len(e.Steps), "lookup"))
	}

	add("Model asked for", e.Model)
	add("Models that worked", strings.Join(e.Models, ", "))
	add("Effort", e.Effort)
	add("Sign-in", askAuthLabel(e.Auth))
	var limits []string
	if e.MaxTurns > 0 {
		limits = append(limits, plural(e.MaxTurns, "step"))
	}
	switch {
	case e.TimeoutSeconds > 0 && e.TimeoutSeconds%60 == 0:
		limits = append(limits, plural(e.TimeoutSeconds/60, "minute"))
	case e.TimeoutSeconds > 0:
		limits = append(limits, plural(e.TimeoutSeconds, "second"))
	}
	if e.MaxBudgetUSD > 0 {
		limits = append(limits, "$"+strconv.FormatFloat(e.MaxBudgetUSD, 'f', 2, 64))
	}
	add("Limits", strings.Join(limits, " · "))
	if e.Instructions {
		add("Instructions", "added to the system prompt")
	}

	if e.InputTokens+e.OutputTokens+e.CacheReadTokens+e.CacheWriteTokens > 0 {
		add("Input tokens", thousands(e.InputTokens))
		add("Cache read", thousands(e.CacheReadTokens))
		add("Cache write", thousands(e.CacheWriteTokens))
		out := thousands(e.OutputTokens)
		if e.ThinkingTokens > 0 {
			out += " (" + thousands(e.ThinkingTokens) + " thinking)"
		}
		add("Output tokens", out)
	}
	if e.CostUSD != nil {
		add("Cost", money(*e.CostUSD))
	} else {
		add("Cost", "not reported")
	}
	if len(e.PerModel) > 1 {
		for _, m := range e.PerModel {
			v := thousands(m.InputTokens+m.CacheReadTokens+m.CacheWriteTokens) + " in, " + thousands(m.OutputTokens) + " out"
			if m.CostUSD != nil {
				v += ", " + money(*m.CostUSD)
			}
			add(m.Model, v)
		}
	}
	add("Session", e.SessionID)
	add("Record", e.ID)
	return out
}

// askLogClear forgets the record.
func (s *Server) askLogClear(w http.ResponseWriter, r *http.Request) {
	v := url.Values{}
	if back := s.backTo(r.FormValue("server")); back != "" {
		v.Set("server", back)
	}
	if err := s.asklog.Clear(); err != nil {
		s.d.Logf("ask history: clear: %v", err)
	} else {
		v.Set("cleared", "1")
	}
	http.Redirect(w, r, "/ask/log?"+v.Encode(), http.StatusSeeOther)
}

// askLogOpen opens the record's file, once there is one.
func (s *Server) askLogOpen(w http.ResponseWriter, r *http.Request) {
	if entries, _ := s.asklog.Entries(); len(entries) > 0 {
		if err := s.d.OpenFile(s.asklog.Path(), "text"); err != nil {
			s.d.Logf("ask history: open: %v", err)
		}
	}
	v := url.Values{}
	if back := s.backTo(r.FormValue("server")); back != "" {
		v.Set("server", back)
	}
	http.Redirect(w, r, "/ask/log?"+v.Encode(), http.StatusSeeOther)
}

// money writes an amount in US dollars: to the cent from a dollar up, and
// to a hundredth of a cent below, where one question's cost lies.
func money(usd float64) string {
	switch {
	case usd == 0:
		return "$0.00"
	case usd < 1:
		return "$" + strconv.FormatFloat(usd, 'f', 4, 64)
	}
	return "$" + strconv.FormatFloat(usd, 'f', 2, 64)
}

// thousands writes n with commas: 1,234,567.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func plural(n int, what string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", what)
	}
	return fmt.Sprintf("%d %ss", n, what)
}
