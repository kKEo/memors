package setup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kKEo/memors/tray/internal/kbcli"
)

// The Decisions and Promote pages are the person's part of tidying. What
// they submit goes through the memors-mcp command line, as a person at a
// terminal would do it: a decision may retire a fact a person recorded,
// and a promotion raises trust, neither of which a tool call can. Nothing
// here is ever decided by a model, and nothing is offered while a run is
// working on the knowledge base.

// maxPassage bounds the text of a passage shown next to what cites it.
const maxPassage = 600

// excerpt shortens text to about max runes, on a word where it can.
func excerpt(text string, max int) string {
	text = strings.TrimSpace(text)
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	cut := string(r[:max])
	if i := strings.LastIndexAny(cut, " \n\t"); i > max*3/4 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " \n\t,;:") + "…"
}

// sentence makes a remark read as a sentence: a capital first, a full
// stop last.
func sentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	r := []rune(text)
	r[0] = unicode.ToUpper(r[0])
	text = string(r)
	if !strings.ContainsAny(text[len(text)-1:], ".!?") {
		text += "."
	}
	return text
}

// factView is a fact as the review pages show it.
type factView struct {
	URI, Statement, Trust, Origin string
	About                         string
	Recorded                      time.Time
	Valid                         string // the time it is valid for, when it says
	Evidence                      *passageView
	Href                          string // opens the fact in the server's window
}

// passageView is the passage a fact cites.
type passageView struct {
	Title, Section, Text, Href string
}

func (s *Server) factView(server string, f kbcli.Fact, evidence map[string]kbcli.Passage) factView {
	v := factView{URI: f.URI, Statement: f.Statement, Trust: f.Trust, Origin: f.Origin, About: strings.Join(f.About, ", "),
		Recorded: f.RecordedAt, Href: memoLink(server, f.URI)}
	day := func(t *time.Time) string {
		if t == nil {
			return "…"
		}
		return t.Local().Format("2 Jan 2006")
	}
	if f.ValidFrom != nil || f.ValidTo != nil {
		v.Valid = day(f.ValidFrom) + " → " + day(f.ValidTo)
	}
	p := f.Evidence
	if p == nil {
		if ev, ok := evidence[f.EvidenceURI]; ok {
			p = &ev
		}
	}
	if p != nil {
		v.Evidence = &passageView{Title: p.Title, Section: p.Section, Text: excerpt(p.Text, maxPassage), Href: memoLink(server, p.URI)}
	}
	return v
}

// decision is one open item a person decides.
type decision struct {
	ID, Kind string
	// A conflict: two facts about Subject that disagree.
	Subject string
	A, B    factView
	Reason  string // why they are taken to disagree
	Rule    string // what memors-mcp would pick
	// A merge: two names that may be one thing.
	NameA, NameB, TypeA, TypeB string
	Score                      string
	// A duplicate: two passages that say nearly the same.
	PassA, PassB passageView
	Alike        string
}

// decisionOf reads one work item; false when it is not one a person
// decides, or its payload cannot be read.
func (s *Server) decisionOf(server string, it kbcli.Item, evidence map[string]kbcli.Passage) (decision, bool) {
	d := decision{ID: it.ID, Kind: it.Kind}
	switch it.Kind {
	case "conflict":
		var c kbcli.Conflict
		if json.Unmarshal(it.Payload, &c) != nil || c.A.URI == "" || c.B.URI == "" {
			return d, false
		}
		d.Subject, d.Reason, d.Rule = c.Subject.Canonical, sentence(c.Reason), c.Rule
		d.A, d.B = s.factView(server, c.A, evidence), s.factView(server, c.B, evidence)
	case "merge":
		var m kbcli.Merge
		if json.Unmarshal(it.Payload, &m) != nil || m.Candidate.A.Canonical == "" {
			return d, false
		}
		c := m.Candidate
		d.NameA, d.NameB, d.TypeA, d.TypeB, d.Reason = c.A.Canonical, c.B.Canonical, c.A.Type, c.B.Type, c.Reason
		if c.Score > 0 {
			d.Score = strconv.Itoa(int(c.Score*100+0.5)) + "%"
		}
	case "duplicate":
		var dup kbcli.Duplicate
		if json.Unmarshal(it.Payload, &dup) != nil || dup.A.URI == "" {
			return d, false
		}
		d.PassA = passageView{Title: dup.A.Title, Text: excerpt(dup.A.Text, maxPassage), Href: memoLink(server, dup.A.URI)}
		d.PassB = passageView{Title: dup.B.Title, Text: excerpt(dup.B.Text, maxPassage), Href: memoLink(server, dup.B.URI)}
		d.Alike = strconv.Itoa(int(dup.Jaccard*100+0.5)) + "%"
	default:
		return d, false
	}
	return d, true
}

type tidyDecisionsData struct {
	Nav      tidyNav
	Problem  string
	Items    []decision
	More     int
	Busy     bool   // a run is working on the knowledge base
	Done     string // what was just decided
	Err      string
	CanScan  bool
	Disabled bool // nothing can be decided right now
}

// maxDecisions bounds the decisions one page shows.
const maxDecisions = 20

func (s *Server) tidyDecisionsPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	q := r.URL.Query()
	t, ok := s.tidyFor(ctx, q.Get("server"))
	if !ok {
		s.tidyGone(w)
		return
	}
	d := tidyDecisionsData{Problem: t.Problem, Done: q.Get("done"), Err: q.Get("err")}
	var summary []kbcli.Namespace
	if t.Problem == "" {
		var err error
		if summary, err = t.KB.Summary(ctx); err != nil {
			d.Problem = t.trouble(err)
		}
	}
	d.Nav = t.nav(tidyDecisions, "/tidy/decisions", q.Get("ns"), summary)
	if d.Problem == "" {
		l, err := t.KB.Items(ctx, d.Nav.NS, kbcli.DecisionKinds, false)
		if err != nil {
			d.Problem = t.trouble(err)
		}
		for _, it := range l.Items {
			dec, ok := s.decisionOf(t.Server, it, l.Evidence)
			if !ok {
				continue
			}
			if len(d.Items) >= maxDecisions {
				d.More++
				continue
			}
			d.Items = append(d.Items, dec)
		}
	}
	d.Busy = s.tidyBusy(t.View.KB)
	d.Disabled = d.Busy || t.ReadOnly != ""
	d.CanScan = d.Problem == "" && !d.Disabled
	s.render(w, "tidy_decisions.html", page{Title: "Decisions · " + t.View.KB, Data: d})
}

// factAddr matches a fact's address.
var factAddr = regexp.MustCompile(`^memo://fact/[A-Za-z0-9_-]{1,64}$`)

// maxReason bounds the reason given with a decision, in bytes.
const maxReason = 500

// tidyDecide records one decision. The item must still be open, and what
// is kept must be one of its two facts: the form is not trusted to say so.
func (s *Server) tidyDecide(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server, ns, id, choice := r.PostForm.Get("server"), r.PostForm.Get("ns"), r.PostForm.Get("item"), r.PostForm.Get("choice")
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	back := func(done, errText string) {
		http.Redirect(w, r, tidyURL("/tidy/decisions", server, ns, "done", done, "err", errText), http.StatusSeeOther)
	}
	switch {
	case t.Problem != "":
		back("", t.Problem)
		return
	case t.ReadOnly != "":
		back("", t.ReadOnly)
		return
	}
	l, err := t.KB.Items(ctx, ns, kbcli.DecisionKinds, false)
	if err != nil {
		back("", t.trouble(err))
		return
	}
	i := slices.IndexFunc(l.Items, func(it kbcli.Item) bool { return it.ID == id })
	if i < 0 {
		back("", "That item is no longer open. It may have been decided elsewhere.")
		return
	}
	it := l.Items[i]
	reason := strings.TrimSpace(r.PostForm.Get("reason"))
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "")
	}
	dec := kbcli.Decision{Reason: reason}
	done := ""
	yes, no := true, false
	keep, isKeep := strings.CutPrefix(choice, "keep:")
	switch {
	case choice == "skip":
		dec.Skip, done = true, "Left as it is, and closed."
	case it.Kind == "conflict" && isKeep:
		var c kbcli.Conflict
		if json.Unmarshal(it.Payload, &c) != nil || !factAddr.MatchString(keep) || (keep != c.A.URI && keep != c.B.URI) {
			back("", "Choose one of the two facts.")
			return
		}
		dec.Keep, done = keep, "Kept the fact you chose; the other is history now."
	case it.Kind == "merge" && choice == "accept":
		dec.Accept, done = &yes, "Merged the two names."
	case it.Kind == "merge" && choice == "reject":
		dec.Accept, done = &no, "Kept the two names apart."
	case it.Kind == "duplicate" && choice == "reviewed":
		dec.Reviewed, done = true, "Marked as seen. Nothing was deleted."
	default:
		back("", "That choice does not fit the item.")
		return
	}
	if !s.tidyClaim(t.View.KB) {
		back("", "Something else is working on this knowledge base. Try again when it is done.")
		return
	}
	_, err = t.KB.Submit(ctx, it.ID, dec)
	s.tidyRelease(t.View.KB)
	if err != nil {
		s.d.Logf("tidy decide %s %s: %v", t.View.KB, it.ID, err)
		back("", t.trouble(err))
		return
	}
	back(done, "")
}

// promotePage is how many facts the Promote page shows at once.
const promotePage = 25

type tidyPromoteData struct {
	Nav      tidyNav
	Problem  string
	Facts    []factView
	Page     int
	Older    string // the link to the next page, when there is one
	Newer    string
	Total    int // facts at agent trust in the namespace
	Busy     bool
	Disabled bool
	Done     string
	Err      string
}

func (s *Server) tidyPromotePage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	q := r.URL.Query()
	t, ok := s.tidyFor(ctx, q.Get("server"))
	if !ok {
		s.tidyGone(w)
		return
	}
	d := tidyPromoteData{Problem: t.Problem, Done: q.Get("done"), Err: q.Get("err"), Page: 1}
	var summary []kbcli.Namespace
	if t.Problem == "" {
		var err error
		if summary, err = t.KB.Summary(ctx); err != nil {
			d.Problem = t.trouble(err)
		}
	}
	d.Nav = t.nav(tidyPromote, "/tidy/promote", q.Get("ns"), summary)
	for _, ns := range summary {
		if ns.Namespace == d.Nav.NS {
			d.Total = ns.Facts["agent"]
		}
	}
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n >= 1 && n <= 10000 {
		d.Page = n
	}
	if d.Problem == "" {
		// One more than a page holds says whether another page follows.
		facts, err := t.KB.Facts(ctx, d.Nav.NS, "agent", promotePage+1, (d.Page-1)*promotePage)
		if err != nil {
			d.Problem = t.trouble(err)
		}
		if len(facts) > promotePage {
			facts = facts[:promotePage]
			d.Older = tidyURL("/tidy/promote", t.Server, d.Nav.NS, "page", strconv.Itoa(d.Page+1))
		}
		for _, f := range facts {
			d.Facts = append(d.Facts, s.factView(t.Server, f, nil))
		}
	}
	if d.Page > 1 {
		page := ""
		if d.Page > 2 {
			page = strconv.Itoa(d.Page - 1)
		}
		d.Newer = tidyURL("/tidy/promote", t.Server, d.Nav.NS, "page", page)
	}
	d.Busy = s.tidyBusy(t.View.KB)
	d.Disabled = d.Busy || t.ReadOnly != ""
	s.render(w, "tidy_promote.html", page{Title: "Promote · " + t.View.KB, Data: d})
}

// tidyPromote raises the facts the person vouches for to user trust: the
// ticked ones, or with "all" every fact the page showed. Only facts are
// taken, only ones the page showed, and only ones still at agent trust.
func (s *Server) tidyPromote(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	server, ns, pageNo := r.PostForm.Get("server"), r.PostForm.Get("ns"), r.PostForm.Get("page")
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	back := func(done, errText string) {
		if pageNo == "1" {
			pageNo = ""
		}
		http.Redirect(w, r, tidyURL("/tidy/promote", server, ns, "page", pageNo, "done", done, "err", errText), http.StatusSeeOther)
	}
	switch {
	case t.Problem != "":
		back("", t.Problem)
		return
	case t.ReadOnly != "":
		back("", t.ReadOnly)
		return
	}
	shown := r.PostForm["shown"]
	picked := r.PostForm["uri"]
	if r.PostForm.Get("do") == "all" {
		picked = shown
	}
	var uris []string
	for _, u := range picked {
		if factAddr.MatchString(u) && slices.Contains(shown, u) && !slices.Contains(uris, u) && len(uris) < promotePage {
			uris = append(uris, u)
		}
	}
	if len(uris) == 0 {
		back("", "Tick the facts you vouch for first.")
		return
	}
	if !s.tidyClaim(t.View.KB) {
		back("", "Something else is working on this knowledge base. Try again when it is done.")
		return
	}
	res, err := t.KB.Promote(ctx, uris, "user", "agent")
	s.tidyRelease(t.View.KB)
	if err != nil {
		s.d.Logf("tidy promote %s: %v", t.View.KB, err)
		back("", t.trouble(err))
		return
	}
	var applied, skipped, failed int
	firstErr := ""
	for _, r := range res {
		switch {
		case r.Applied:
			applied++
		case r.Error != "":
			failed++
			if firstErr == "" {
				firstErr = r.Error
			}
		default:
			skipped++
		}
	}
	done := ""
	if applied > 0 {
		done = fmt.Sprintf("%s promoted: you vouch for %s now.", plural(applied, "fact"), map[bool]string{true: "it", false: "them"}[applied == 1])
	}
	if skipped > 0 {
		done = strings.TrimSpace(done + " " + plural(skipped, "fact") + " had been changed meanwhile and " + map[bool]string{true: "was", false: "were"}[skipped == 1] + " left alone.")
	}
	errText := ""
	if failed > 0 {
		errText = plural(failed, "fact") + " could not be promoted: " + firstErr
	}
	back(done, errText)
}
