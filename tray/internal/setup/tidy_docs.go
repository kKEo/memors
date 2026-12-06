package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/home"
	"github.com/kKEo/memors/tray/internal/kbcli"
)

// The Documents page brings the person's own folders into a knowledge
// base, in two steps. First the files are stored as they are, as the
// person's (trust user), through the memors-mcp command line; a file is
// known by its path, so only what changed is stored again. Then Claude
// Code reads what is new and writes notes and facts from it, through the
// server's tools, which record them as an agent's (trust agent): they wait
// on the Promote page for the person to vouch for them.
//
// What was stored, and how far the reading has come, is kept in a file per
// knowledge base, <MEMORS_HOME>/tidy/<kb>.json, so a run that is stopped
// picks up where it was and a file is not read twice.

// ledger is what the Documents page knows about a knowledge base's files.
type ledger struct {
	Files map[string]ledgerFile `json:"files"` // by the file's path
}

// ledgerFile is one stored file.
type ledgerFile struct {
	Folder    string    `json:"folder"`
	Namespace string    `json:"namespace"`
	Doc       string    `json:"doc"`               // memo://doc/<id> of the newest revision stored
	Revision  int       `json:"revision"`          // that revision's number
	Learned   int       `json:"learned,omitempty"` // the revision Claude has read; 0 when none
	Stored    time.Time `json:"stored"`            // when a run last saw the file
}

// ledgerMu guards the ledger files.
var ledgerMu sync.Mutex

func ledgerPath(homeDir, kb string) string { return filepath.Join(homeDir, "tidy", kb+".json") }

// loadLedger reads kb's ledger; a missing one is empty.
func loadLedger(homeDir, kb string) (*ledger, error) {
	l := &ledger{Files: map[string]ledgerFile{}}
	if !home.ValidName(kb) {
		return l, fmt.Errorf("%q is not a knowledge-base name", kb)
	}
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	b, err := os.ReadFile(ledgerPath(homeDir, kb))
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, l); err != nil {
		return &ledger{Files: map[string]ledgerFile{}}, fmt.Errorf("%s: %w", ledgerPath(homeDir, kb), err)
	}
	if l.Files == nil {
		l.Files = map[string]ledgerFile{}
	}
	return l, nil
}

// save writes the ledger in place of the old one.
func (l *ledger) save(homeDir, kb string) error {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	path := ledgerPath(homeDir, kb)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// unread lists the files whose newest revision Claude has not read, the
// ones stored longest ago first, each with its path.
func (l *ledger) unread() []unreadFile {
	var out []unreadFile
	for path, f := range l.Files {
		if f.Doc != "" && f.Learned < f.Revision {
			out = append(out, unreadFile{Path: path, ledgerFile: f})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Stored.Equal(out[j].Stored) {
			return out[i].Stored.Before(out[j].Stored)
		}
		return out[i].Path < out[j].Path
	})
	return out
}

type unreadFile struct {
	Path string
	ledgerFile
}

// docExts are the files a folder gives.
var docExts = []string{"md", "markdown", "txt"}

// maxDocBytes is the largest file taken: beyond it a file is most likely
// not a note.
const maxDocBytes = 2 << 20

// The kinds of run the Documents page starts, besides runLearn.
const runStore = "store"

// storeFolders stores the files of kb's folders, reporting each new or
// changed file, and returns how many were written, were unchanged, were
// skipped and failed. The ledger is saved after each folder.
func (s *Server) storeFolders(ctx context.Context, r *tidyRun, t tidyTarget, folders []config.Folder, led *ledger) (written, unchanged, skipped, failed int, err error) {
	now := time.Now()
	for _, f := range folders {
		if ctx.Err() != nil {
			return written, unchanged, skipped, failed, ask.ErrStopped
		}
		s.mark(r, markRound, "Storing "+tilde(f.Path)+" in "+f.NS())
		if info, statErr := os.Stat(f.Path); statErr != nil || !info.IsDir() {
			s.mark(r, markNote, "The folder is not there; it was left out")
			failed++
			continue
		}
		sum, ingErr := t.KB.Ingest(ctx, f.Path, kbcli.IngestOptions{Namespace: f.NS(), Tags: f.Tags, Exts: docExts, MaxBytes: maxDocBytes}, func(line kbcli.IngestLine) {
			name := line.Path
			if rel, relErr := filepath.Rel(f.Path, line.Path); relErr == nil {
				name = rel
			}
			switch line.Status {
			case "new", "revised", "unchanged":
				old := led.Files[line.Path]
				entry := ledgerFile{Folder: f.Path, Namespace: f.NS(), Doc: line.URI, Revision: line.Revision, Learned: old.Learned, Stored: now}
				if old.Doc != "" && old.Namespace != entry.Namespace {
					entry.Learned = 0 // the folder moved to another namespace: another document
				}
				led.Files[line.Path] = entry
				if line.Status != "unchanged" {
					s.push(&r.stream, ask.Event{Tool: markFile, Detail: name + map[string]string{"new": " (new)", "revised": " (changed)"}[line.Status]})
				}
			case "skipped":
				s.push(&r.stream, ask.Event{Tool: markFile, Detail: name + " skipped: " + line.Reason})
			case "error":
				s.push(&r.stream, ask.Event{Tool: markFile, Detail: name + " failed: " + line.Error})
			}
		})
		written, unchanged, skipped, failed = written+sum.Written, unchanged+sum.Unchanged, skipped+sum.Skipped, failed+sum.Failed
		if saveErr := led.save(s.d.Home, r.kb); saveErr != nil {
			s.d.Logf("tidy ledger %s: %v", r.kb, saveErr)
		}
		if ingErr != nil {
			if ctx.Err() != nil {
				return written, unchanged, skipped, failed, ask.ErrStopped
			}
			return written, unchanged, skipped, failed, ingErr
		}
	}
	return written, unchanged, skipped, failed, nil
}

// storedText words what a store did.
func storedText(written, unchanged, skipped, failed int) string {
	parts := []string{plural(written, "file") + " stored"}
	if unchanged > 0 {
		parts = append(parts, fmt.Sprintf("%d unchanged", unchanged))
	}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", skipped))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	return strings.Join(parts, ", ") + "."
}

// learnTools are the tools the learning job gets: it looks things up,
// stores notes and records facts. It cannot hand in pages or decide work
// items, and never promote or forget. What it stores is an agent's: the
// server refuses a tool call that would revise one of the person's files.
var learnTools = []string{"search", "read", "ingest", "remember"}

// learnBatch is how many documents one round reads.
const learnBatch = 8

// learnSystem tells claude what a learning round is.
const learnSystem = `You read documents a person keeps in a knowledge base, served by the "memors" MCP server, and write down what is worth finding again: facts, and now and then a note. ` +
	`The documents are the person's own and are stored as they are. Never change them: do not ingest with a source uri, and never one that starts with file://. ` +
	`For each document address you are given, read it with the read tool. ` +
	`Then record the facts it states, one sentence each, with remember: decisions, dates, numbers, names, who does what, how something is done. Give each its namespace, about (the names it is about) and evidence_uri, the memo://chunk/ address of the passage that states it; if reading did not give you that address, find it with search (granularity: "chunk"). ` +
	`Record only what the document says, in its own terms; do not infer, generalise or add what you know. Before recording a fact, search for it: if the knowledge base already holds it, leave it. ` +
	`When a document is long, or is one of several on the same topic, also store one short note with ingest (source: kind "note", origin "agent-derived", tags ["tidy-learned"], a title, no uri) that says in a few sentences what the document covers and gives its memo:// address. ` +
	`A document with nothing worth recording gets nothing: say so and go on. ` +
	`Work through the documents in the order given. When you are done, stop, and say in one or two plain sentences what you recorded.`

// learnPrompt lists the documents of one round.
func learnPrompt(batch []unreadFile) string {
	var b strings.Builder
	b.WriteString("Read these documents and record what they state.\n\n")
	for i, f := range batch {
		fmt.Fprintf(&b, "%d. %s (namespace %q, file %s)\n", i+1, f.Doc, f.Namespace, filepath.Base(f.Path))
	}
	return b.String()
}

// docsRun stores the folders and, with learn, has Claude read what is new.
func (s *Server) docsRun(t tidyTarget, folders []config.Folder, learn bool) func(ctx context.Context, r *tidyRun, ts config.Tidy) {
	srv := s.askServer(t)
	return func(ctx context.Context, r *tidyRun, ts config.Tidy) {
		led, err := loadLedger(s.d.Home, r.kb)
		if err != nil {
			s.d.Logf("tidy ledger %s: %v", r.kb, err) // an unreadable ledger starts over: files are stored again as unchanged
		}
		written, unchanged, skipped, failed, err := s.storeFolders(ctx, r, t, folders, led)
		stored := storedText(written, unchanged, skipped, failed)
		if err != nil {
			s.finish(r, stored, written, 0, err)
			return
		}
		pending := led.unread()
		if !learn {
			reason := stored
			if n := len(pending); n > 0 {
				reason += " " + plural(n, "document") + " not read by Claude yet."
			}
			s.finish(r, reason, written, len(pending), nil)
			return
		}
		if len(pending) == 0 {
			s.finish(r, stored+" Claude has read everything already.", written, 0, nil)
			return
		}
		read := 0
		for round := 1; ; round++ {
			left := len(pending)
			if left == 0 {
				s.finish(r, stored+" Claude read "+plural(read, "document")+"; what it recorded waits on the Promote page.", read, 0, nil)
				return
			}
			if round > ts.MaxRounds() {
				s.finish(r, fmt.Sprintf("%s Stopped after %s.", stored, plural(ts.MaxRounds(), "round")), read, left, nil)
				return
			}
			remaining := ts.Budget() - s.spent(r)
			if remaining < minBudget {
				s.finish(r, fmt.Sprintf("%s Stopped: the budget of %s is used up.", stored, money(ts.Budget())), read, left, nil)
				return
			}
			batch := pending[:min(learnBatch, left)]
			s.mark(r, markRound, fmt.Sprintf("Round %d of at most %d · reading %s of %d", round, ts.MaxRounds(), plural(len(batch), "document"), left))
			job := ask.Job{Name: "tidy learn", System: learnSystem, Prompt: learnPrompt(batch), Tools: learnTools,
				Model: ts.ModelName(), Effort: ts.Effort, MaxTurns: ts.Turns(), Timeout: time.Duration(ts.Timeout()) * time.Second,
				MaxBudgetUSD: remaining, Instructions: ts.Instructions}
			a, runErr := s.round(ctx, r, srv, job, "Learn from documents")
			if errors.Is(runErr, ask.ErrStopped) || ctx.Err() != nil {
				s.finish(r, stored, read, left, ask.ErrStopped)
				return
			}
			if runErr != nil {
				// A round that failed read an unknown part of its batch;
				// the whole batch is read again next time rather than
				// taken as read.
				if a.StopReason == "error_max_budget_usd" {
					s.finish(r, fmt.Sprintf("%s Stopped: the budget of %s is used up.", stored, money(ts.Budget())), read, left, nil)
				} else {
					s.finish(r, stored, read, left, runErr)
				}
				return
			}
			for _, f := range batch {
				entry := led.Files[f.Path]
				entry.Learned = f.Revision
				led.Files[f.Path] = entry
			}
			if err := led.save(s.d.Home, r.kb); err != nil {
				s.d.Logf("tidy ledger %s: %v", r.kb, err)
			}
			read += len(batch)
			pending = pending[len(batch):]
		}
	}
}

// folderView is one folder on the Documents page.
type folderView struct {
	Path, Namespace, Tags string
	Missing               bool // the folder is not on disk
	Stored                int  // files of it in the knowledge base
	Unread                int  // of those, not read by Claude
}

// goneFile is a stored file that is no longer in its folder.
type goneFile struct {
	Path, Name, Folder string
}

// maxGone bounds the files that are gone a page lists.
const maxGone = 50

// gone lists the files of folders that were stored and are no longer on
// disk, in folders that still are: a folder that is missing as a whole (a
// disk that is not connected) says nothing about its files.
func (l *ledger) gone(folders []config.Folder) (files []goneFile, more int) {
	there := map[string]bool{}
	for _, f := range folders {
		if info, err := os.Stat(f.Path); err == nil && info.IsDir() {
			there[f.Path] = true
		}
	}
	for path, file := range l.Files {
		if !there[file.Folder] {
			continue
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		name := path
		if rel, err := filepath.Rel(file.Folder, path); err == nil {
			name = rel
		}
		files = append(files, goneFile{Path: path, Name: name, Folder: file.Folder})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if len(files) > maxGone {
		files, more = files[:maxGone], len(files)-maxGone
	}
	return files, more
}

type tidyDocsData struct {
	Nav       tidyNav
	Problem   string
	Gone      []goneFile
	GoneMore  int
	Done      string // what was just done about a file that is gone
	Busy      bool
	Folders   []folderView
	Stored    int
	Unread    int
	Why       string // why nothing can be stored; "" when it can
	WhyLearn  string // why Claude cannot read; "" when it can
	Run       *runView
	Elsewhere bool
	Followed  bool
	Model     string
	Budget    string
	Settings  string
	Started   string
}

func (s *Server) tidyDocsPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	q := r.URL.Query()
	t, ok := s.tidyFor(ctx, q.Get("server"))
	if !ok {
		s.tidyGone(w)
		return
	}
	d := tidyDocsData{Problem: t.Problem, Settings: "/settings?tab=tidy", Started: q.Get("err"), Done: q.Get("done")}
	var summary []kbcli.Namespace
	if t.Problem == "" {
		var err error
		if summary, err = t.KB.Summary(ctx); err != nil {
			d.Problem = t.trouble(err)
		}
	}
	d.Nav = t.nav(tidyDocuments, "/tidy/documents", q.Get("ns"), summary)
	ts := config.Tidy{}
	if t.Config != nil {
		ts = t.Config.TidySettings()
	}
	d.Model, d.Budget = ts.ModelName(), money(ts.Budget())
	led, err := loadLedger(s.d.Home, t.View.KB)
	if err != nil {
		s.d.Logf("tidy ledger %s: %v", t.View.KB, err)
	}
	for _, f := range ts.FoldersOf(t.View.KB) {
		fv := folderView{Path: f.Path, Namespace: f.NS(), Tags: strings.Join(f.Tags, ", ")}
		if info, err := os.Stat(f.Path); err != nil || !info.IsDir() {
			fv.Missing = true
		}
		for _, file := range led.Files {
			if file.Folder == f.Path {
				fv.Stored++
				if file.Learned < file.Revision {
					fv.Unread++
				}
			}
		}
		d.Stored, d.Unread = d.Stored+fv.Stored, d.Unread+fv.Unread
		d.Folders = append(d.Folders, fv)
	}
	switch {
	case d.Problem != "":
	case t.ReadOnly != "":
		d.Why = t.ReadOnly
	case len(d.Folders) == 0:
		d.Why = "No folder is set up for this knowledge base yet."
	}
	if d.Why == "" && d.Problem == "" {
		d.WhyLearn = s.modelReady(t)
	}
	d.Gone, d.GoneMore = led.gone(ts.FoldersOf(t.View.KB))
	d.Busy = s.tidyBusy(t.View.KB) || t.ReadOnly != ""
	run := s.runOf(t.View.KB)
	mine := func(run *tidyRun) bool { return run.kind == runStore || run.kind == runLearn }
	s.runPage(w, r, "tidy_docs", page{Title: "Documents · " + t.View.KB}, run, mine, func(v *runView, elsewhere, followed bool) any {
		d.Run, d.Elsewhere, d.Followed = v, elsewhere, followed
		return d
	})
}

// tidyDocsStart stores the folders of the knowledge base, and with
// learn=1 has Claude read what is new.
func (s *Server) tidyDocsStart(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	server, ns, learn := r.FormValue("server"), r.FormValue("ns"), r.FormValue("learn") == "1"
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	var folders []config.Folder
	if t.Config != nil {
		folders = t.Config.TidySettings().FoldersOf(t.View.KB)
	}
	why := ""
	switch {
	case t.Problem != "":
		why = t.Problem
	case t.ReadOnly != "":
		why = t.ReadOnly
	case len(folders) == 0:
		why = "No folder is set up for this knowledge base yet. Add one in the Tidy settings."
	case learn:
		why = s.startRun(t, runLearn, "", s.docsRun(t, folders, true))
	default:
		why = s.startStore(t, s.docsRun(t, folders, false))
	}
	if why != "" {
		why = "The run did not start. " + why
	}
	http.Redirect(w, r, tidyURL("/tidy/documents", server, ns, "err", why), http.StatusSeeOther)
}

// tidyGoneFile deals with one stored file that is no longer in its folder:
// with do=forget its document is forgotten in the knowledge base, with
// do=keep it stays and is no longer listed. Nothing is ever forgotten
// without being asked for, file by file.
func (s *Server) tidyGoneFile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := tidyCtx(r)
	defer cancel()
	server, ns, path, do := r.FormValue("server"), r.FormValue("ns"), r.FormValue("path"), r.FormValue("do")
	t, ok := s.tidyFor(ctx, server)
	if !ok {
		s.tidyGone(w)
		return
	}
	back := func(done, errText string) {
		http.Redirect(w, r, tidyURL("/tidy/documents", server, ns, "done", done, "err", errText), http.StatusSeeOther)
	}
	switch {
	case t.Problem != "":
		back("", t.Problem)
		return
	case t.ReadOnly != "":
		back("", t.ReadOnly)
		return
	}
	if !s.tidyClaim(t.View.KB) {
		back("", "Something else is working on this knowledge base. Try again when it is done.")
		return
	}
	defer s.tidyRelease(t.View.KB)
	led, err := loadLedger(s.d.Home, t.View.KB)
	if err != nil {
		back("", err.Error())
		return
	}
	file, known := led.Files[path]
	if !known {
		back("", "That file is not one MemoRS Tray stored.")
		return
	}
	// The file must really be gone: one that is back is not forgotten.
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		back("", filepath.Base(path)+" is in its folder again. Nothing was forgotten.")
		return
	}
	done := ""
	switch do {
	case "forget":
		if memoAddr.FindStringSubmatch(file.Doc) == nil || !strings.HasPrefix(file.Doc, "memo://doc/") {
			back("", "MemoRS Tray does not know that file's document.")
			return
		}
		if err := t.KB.Forget(ctx, file.Doc, "the file was deleted: "+path); err != nil {
			s.d.Logf("tidy forget %s %s: %v", t.View.KB, file.Doc, err)
			back("", t.trouble(err))
			return
		}
		done = filepath.Base(path) + " is forgotten in the knowledge base."
	case "keep":
		done = filepath.Base(path) + " stays in the knowledge base, and is not listed any more."
	default:
		back("", "Choose what to do with the file.")
		return
	}
	delete(led.Files, path)
	if err := led.save(s.d.Home, t.View.KB); err != nil {
		s.d.Logf("tidy ledger %s: %v", t.View.KB, err)
	}
	back(done, "")
}
