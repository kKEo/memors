package setup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
	"github.com/kKEo/memors/tray/internal/menu"
)

// The Tidy window keeps one running server's knowledge base in order. It
// has a page per job: an overview of what is left, Compact (a model writes
// the pages), Decisions (a person settles what no model should), Documents
// (the person's own folders) and Promote (facts the person vouches for).
//
// What a person does goes through the memors-mcp command line (package
// kbcli), which is the human channel: it may raise trust and override any
// record. What a model does goes through Claude Code and the server's MCP
// tools (package ask), which may not. The two never mix: no model is ever
// given a way to promote.

// KB is what the Tidy window does to a knowledge base on the person's
// behalf (*kbcli.Client).
type KB interface {
	Summary(ctx context.Context) ([]kbcli.Namespace, error)
	Items(ctx context.Context, ns string, kinds []string, scan bool) (kbcli.Listing, error)
	Submit(ctx context.Context, id string, d kbcli.Decision) (kbcli.Report, error)
	Facts(ctx context.Context, ns, trust string, limit, offset int) ([]kbcli.Fact, error)
	Promote(ctx context.Context, uris []string, to, ifTrust string) ([]kbcli.TrustResult, error)
	Ingest(ctx context.Context, dir string, o kbcli.IngestOptions, onLine func(kbcli.IngestLine)) (kbcli.IngestSummary, error)
	Forget(ctx context.Context, uri, reason string) error
}

// The Tidy window's pages, in the order of its link bar.
const (
	tidyOverview  = "overview"
	tidyCompact   = "compact"
	tidyDecisions = "decisions"
	tidyDocuments = "documents"
	tidyPromote   = "promote"
)

// tidySection is one entry of the link bar.
type tidySection struct {
	ID, Label, Path string
}

var tidySections = []tidySection{
	{tidyOverview, "Overview", "/tidy"},
	{tidyCompact, "Compact", "/tidy/compact"},
	{tidyDecisions, "Decisions", "/tidy/decisions"},
	{tidyDocuments, "Documents", "/tidy/documents"},
	{tidyPromote, "Promote", "/tidy/promote"},
}

// tidyTarget is the knowledge base a Tidy page works on.
type tidyTarget struct {
	Server string // the menu key of its server
	View   menu.ServerView
	KB     KB
	Config *config.Config
	// Problem says why the page can show nothing at all; ReadOnly why it
	// can show but not change.
	Problem  string
	ReadOnly string
	// Memors is the installed memors-mcp, as a line for the reader.
	Memors string
}

// trouble words a failed knowledge-base command for the page. When the
// reader can do something about it, that comes first, and what memors-mcp
// said follows on a line of its own, which the page shows as a detail.
func (t tidyTarget) trouble(err error) string {
	var old *kbcli.TooOld
	if errors.As(err, &old) {
		return "The installed memors-mcp is older than MemoRS Tray and cannot tidy a knowledge base yet. " +
			"Update it in Settings, under General: memors-mcp, Check for updates…. Then restart the server from the menu bar.\n" +
			t.Memors + " answered: " + strings.TrimPrefix(old.Detail, "memors-mcp ")
	}
	return err.Error()
}

// tidyFor describes server as the Tidy pages need it; false when the
// server is not running (any more).
func (s *Server) tidyFor(ctx context.Context, server string) (tidyTarget, bool) {
	t := tidyTarget{Server: server}
	if server == "" || s.d.Connection == nil || s.d.KB == nil {
		return t, false
	}
	v, ok := s.d.Connection(server)
	if !ok || v.URL == "" {
		return t, false
	}
	t.View = v
	cfg, _, _ := s.loadConfig()
	t.Config = cfg
	bin, version, err := s.memors(ctx, cfg)
	if err != nil {
		t.Problem = err.Error()
		return t, true
	}
	// The command line works on <MEMORS_HOME>/kb/<name>.db. A server that
	// serves another file under that name is not this knowledge base.
	if snap := v.Snapshot; snap != nil && snap.KBPath != "" && !samePath(snap.KBPath, filepath.Join(s.d.Home, "kb", v.KB+".db")) {
		t.Problem = "This server keeps its knowledge base in " + tilde(snap.KBPath) + ", outside MemoRS Tray's folder, so it cannot be tidied from here."
		return t, true
	}
	t.Memors = tilde(memorsLine(bin, version, nil))
	env := map[string]string{}
	for k, val := range cfg.Env {
		env[k] = val
	}
	if srv := cfg.Find(v.KB); srv != nil {
		for k, val := range srv.Env {
			env[k] = val
		}
	}
	t.KB = s.d.KB(bin, v.KB, env)
	switch snap := v.Snapshot; {
	case snap == nil:
		t.ReadOnly = "The server does not answer right now, so nothing can be changed."
	case version != "" && snap.Version != "" && !sameVersion(snap.Version, version):
		// A newer command line would bring the file to its own schema
		// under the running server.
		t.ReadOnly = "The server runs memors-mcp " + snap.Version + " and the installed one is " + version + ". Restart the server from the menu bar, then tidy."
	}
	return t, true
}

// samePath compares two paths as the file system sees them.
func samePath(a, b string) bool {
	clean := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	return clean(a) == clean(b)
}

// sameVersion compares two version strings, with or without their "v".
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

// tidyNav is what every Tidy page shows above its content.
type tidyNav struct {
	Server, KB string
	NS         string   // the namespace the page shows
	Namespaces []string // every namespace of the knowledge base
	Section    string
	Sections   []tidySection
	ReadOnly   string
	Path       string // this page, for the namespace chooser
}

// Href is the link to a section, for this server and namespace.
func (n tidyNav) Href(sec tidySection) string { return tidyURL(sec.Path, n.Server, n.NS) }

// tidyURL is a Tidy page's address.
func tidyURL(path, server, ns string, extra ...string) string {
	v := url.Values{"server": {server}}
	if ns != "" {
		v.Set("ns", ns)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		if extra[i+1] != "" {
			v.Set(extra[i], extra[i+1])
		}
	}
	return path + "?" + v.Encode()
}

// nav builds the link bar for a page, and picks the namespace it shows:
// the one asked for when the knowledge base has it, else "default" when it
// has that, else its first.
func (t tidyTarget) nav(section, path, wantNS string, summary []kbcli.Namespace) tidyNav {
	n := tidyNav{Server: t.Server, KB: t.View.KB, Section: section, Sections: tidySections, ReadOnly: t.ReadOnly, Path: path}
	for _, ns := range summary {
		n.Namespaces = append(n.Namespaces, ns.Namespace)
	}
	sort.Strings(n.Namespaces)
	switch {
	case slices.Contains(n.Namespaces, wantNS):
		n.NS = wantNS
	case slices.Contains(n.Namespaces, "default"):
		n.NS = "default"
	case len(n.Namespaces) > 0:
		n.NS = n.Namespaces[0]
	}
	return n
}

// tidyRow is one namespace on the overview.
type tidyRow struct {
	Namespace  string
	ToWrite    int // open items a model can write
	ToDecide   int // open items a person decides
	AgentFacts int // facts no person has vouched for
	Findings   int // lint findings
	Detail     string
}

// lastRun is the newest Tidy run of a knowledge base, as the record has it.
type lastRun struct {
	What   string // what it was
	When   time.Time
	Rounds int
	Cost   string // empty when none was reported
	Live   bool   // it is on now
	Link   string // the page that shows it
}

// lastTidy finds kb's newest run: the one on now, else the newest in the
// record. Only runs that used a model are in the record.
func (s *Server) lastTidy(server, kb, ns string) *lastRun {
	if run := s.runOf(kb); run != nil && !run.over() {
		lr := &lastRun{What: "Compacting " + run.ns, When: run.started, Live: true, Link: tidyURL("/tidy/compact", server, run.ns)}
		if run.kind != runCompact {
			lr.What, lr.Link = "Storing and reading your documents", tidyURL("/tidy/documents", server, ns)
		}
		return lr
	}
	entries, err := s.asklog.Entries()
	if err != nil {
		return nil
	}
	var lr *lastRun
	conv, cost, priced := "", 0.0, false
	for i := len(entries) - 1; i >= 0; i-- { // newest first
		e := entries[i]
		if !e.Tidy() || e.KB != kb {
			continue
		}
		if lr == nil {
			conv = e.Conversation
			lr = &lastRun{What: "A compaction", Link: tidyURL("/tidy/compact", server, ns)}
			if e.Kind == asklog.KindLearn {
				lr.What, lr.Link = "Reading your documents", tidyURL("/tidy/documents", server, ns)
			}
		}
		if e.Conversation != conv {
			break
		}
		lr.Rounds++
		lr.When = e.Time // the oldest round of the run is when it started
		if e.CostUSD != nil {
			cost, priced = cost+*e.CostUSD, true
		}
	}
	if lr != nil && priced {
		lr.Cost = money(cost)
	}
	return lr
}

type tidyOverviewData struct {
	Last     *lastRun
	Nav      tidyNav
	Problem  string
	Rows     []tidyRow
	Total    tidyRow
	Folders  int    // folders set up for this knowledge base
	Scanned  bool   // the page comes back from a scan
	ScanErr  string // why the scan failed
	CanScan  bool
	Settings string // the link to the Tidy settings
}

// Clean reports whether nothing is left to do.
func (d tidyOverviewData) Clean() bool {
	return d.Total.ToWrite == 0 && d.Total.ToDecide == 0 && d.Total.AgentFacts == 0 && d.Total.Findings == 0
}

// tidyCtx bounds what a Tidy page waits for memors-mcp.
func tidyCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 30*time.Second)
}

// tidyGone answers for a server that is not running.
func (s *Server) tidyGone(w http.ResponseWriter) {
	s.render(w, "tidy_gone.html", page{Title: "Tidy up the knowledge base"})
}

func (s *Server) tidyPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	q := r.URL.Query()
	t, ok := s.tidyFor(ctx, q.Get("server"))
	if !ok {
		s.tidyGone(w)
		return
	}
	d := tidyOverviewData{Problem: t.Problem, Scanned: q.Get("scanned") == "1", ScanErr: q.Get("err"), Settings: "/settings?tab=tidy"}
	var summary []kbcli.Namespace
	if t.Problem == "" {
		var err error
		if summary, err = t.KB.Summary(ctx); err != nil {
			d.Problem = t.trouble(err)
		}
	}
	d.Nav = t.nav(tidyOverview, "/tidy", q.Get("ns"), summary)
	for _, ns := range summary {
		row := tidyRow{Namespace: ns.Namespace, ToWrite: ns.Count(kbcli.WriterKinds), ToDecide: ns.Count(kbcli.DecisionKinds), AgentFacts: ns.Facts["agent"]}
		for _, n := range ns.Findings {
			row.Findings += n
		}
		row.Detail = countsText(ns.Findings)
		d.Rows = append(d.Rows, row)
		d.Total.ToWrite += row.ToWrite
		d.Total.ToDecide += row.ToDecide
		d.Total.AgentFacts += row.AgentFacts
		d.Total.Findings += row.Findings
	}
	if t.Config != nil {
		d.Folders = len(t.Config.TidySettings().FoldersOf(t.View.KB))
	}
	d.CanScan = d.Problem == "" && t.ReadOnly == "" && !s.tidyBusy(t.View.KB)
	d.Last = s.lastTidy(t.Server, t.View.KB, d.Nav.NS)
	s.render(w, "tidy.html", page{Title: "Tidy " + t.View.KB, Data: d})
}

// tidyScan looks for new work: it scans the knowledge base, which records
// the work items it finds, and comes back to the overview.
func (s *Server) tidyScan(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	server, ns := r.FormValue("server"), r.FormValue("ns")
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	errText := ""
	switch {
	case t.Problem != "":
		errText = t.Problem
	case t.ReadOnly != "":
		errText = t.ReadOnly
	case !s.tidyClaim(t.View.KB):
		errText = "Something else is working on this knowledge base. Try again when it is done."
	default:
		_, err := t.KB.Items(ctx, "", nil, true)
		s.tidyRelease(t.View.KB)
		if err != nil {
			s.d.Logf("tidy scan %s: %v", t.View.KB, err)
			errText = t.trouble(err)
		}
	}
	if r.FormValue("back") == tidyDecisions {
		http.Redirect(w, r, tidyURL("/tidy/decisions", server, ns, "err", errText), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, tidyURL("/tidy", server, ns, "scanned", "1", "err", errText), http.StatusSeeOther)
}

// tidyClaim marks kb as being changed from this window, so two changes
// never run at once; false when one already is. tidyRelease gives it back.
func (s *Server) tidyClaim(kb string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tidyLock[kb] {
		return false
	}
	if s.tidyLock == nil {
		s.tidyLock = map[string]bool{}
	}
	s.tidyLock[kb] = true
	return true
}

func (s *Server) tidyRelease(kb string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tidyLock, kb)
}

// tidyBusy reports whether kb is being changed from this window.
func (s *Server) tidyBusy(kb string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tidyLock[kb]
}

// countsText words a count per name: "2 missing-page, 1 stale-page".
func countsText(m map[string]int) string {
	names := make([]string, 0, len(m))
	for k, n := range m {
		if n > 0 {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, plural(m[k], strings.ReplaceAll(k, "-", " ")))
	}
	return strings.Join(parts, ", ")
}
