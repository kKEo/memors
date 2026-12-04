package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
)

// docsHarness is a tidyHarness with one folder set up for "work", Claude
// Code faked, and n files that memors-mcp reports as new.
func docsHarness(t *testing.T, n int) (*harness, *fakeKB, *fakeJobber, string) {
	t.Helper()
	h, kb := tidyHarness(t)
	dir := t.TempDir()
	if err := (&config.Config{Tidy: &config.Tidy{Folders: []config.Folder{{KB: "work", Path: dir, Namespace: "notes", Tags: []string{"mine"}}, {KB: "other", Path: "/elsewhere"}}}}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("n%02d.md", i)), []byte("# note\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		kb.lines = append(kb.lines, kbcli.IngestLine{Path: filepath.Join(dir, fmt.Sprintf("n%02d.md", i)), URI: fmt.Sprintf("memo://doc/d%02d", i),
			SourceURI: "file://" + filepath.Join(dir, fmt.Sprintf("n%02d.md", i)), Status: "new", Revision: 1, Chunks: 2})
	}
	j := &fakeJobber{cost: 0.1}
	h.s.d.Job = j.Job
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }
	return h, kb, j, dir
}

func ledgerOf(t *testing.T, h *harness) *ledger {
	t.Helper()
	l, err := loadLedger(h.home, "work")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Only storing runs no model: the files are stored as the person's, and
// the page says how many Claude has not read.
func TestTidyDocsStoreOnly(t *testing.T) {
	h, kb, j, dir := docsHarness(t, 3)
	kb.lines[1].Status, kb.lines[1].Revision = "revised", 2
	kb.lines[2].Status = "unchanged"
	kb.lines = append(kb.lines, kbcli.IngestLine{Path: filepath.Join(dir, "big.md"), Status: "skipped", Reason: "larger than 2097152 bytes"},
		kbcli.IngestLine{Path: filepath.Join(dir, "bad.md"), Status: "error", Error: "content is empty"})

	body := h.enter(tidyPath("/tidy/documents"))
	lacks(t, "documents page", body, "<h1>Your documents in <b>work</b></h1>", tilde(dir), "<td>notes</td>", "tags: mine",
		`<button class="primary">Store and read</button>`, `<button>Store</button>`, `class="current" aria-current="page">Documents</a>`)
	if strings.Contains(body, "/elsewhere") || strings.Contains(body, "<script") {
		t.Errorf("documents page:\n%s", body)
	}

	page := h.follow("/tidy/documents", tidyForm()).rest()
	lacks(t, "after storing", page, "2 files stored, 1 unchanged, 1 skipped, 1 failed. 3 documents not read by Claude yet.",
		`<td class="n">3</td><td class="n">3</td>`)
	waitRun(t, h)
	if n := len(j.seen()); n != 0 {
		t.Errorf("storing ran claude %d times", n)
	}
	if got := kb.seen(); !slices.Contains(got, "ingest "+dir+" ns=notes tags=mine") {
		t.Errorf("calls = %v", got)
	}
	led := ledgerOf(t, h)
	if len(led.Files) != 3 {
		t.Fatalf("ledger = %+v", led.Files)
	}
	f := led.Files[filepath.Join(dir, "n02.md")]
	if f.Doc != "memo://doc/d02" || f.Revision != 2 || f.Learned != 0 || f.Namespace != "notes" || f.Folder != dir || f.Stored.IsZero() {
		t.Errorf("ledger entry = %+v", f)
	}
	if entries := rounds(t, h); len(entries) != 0 {
		t.Errorf("storing wrote %d entries to the record", len(entries))
	}
	_, body = h.get(h.s.Origin() + tidyPath("/tidy/documents"))
	lacks(t, "page after storing", body, "Last run", "n01.md (new)", "n02.md (changed)", "big.md skipped: larger than", "bad.md failed: content is empty", "What it did:")
	if strings.Contains(body, "n03.md") {
		t.Error("an unchanged file is listed")
	}
	if strings.Contains(body, "<dt>Cost</dt>") {
		t.Error("a store shows a cost")
	}
}

// Store and read: Claude reads the new documents a batch per round, with
// the tools of the learning job only, and a document is read once.
func TestTidyDocsStoreAndRead(t *testing.T) {
	h, kb, j, dir := docsHarness(t, 10)
	h.enter(tidyPath("/tidy/documents"))
	j.gate, j.began = make(chan struct{}), make(chan struct{}, 1)
	f := h.follow("/tidy/documents", tidyForm("learn", "1"))
	f.until("Round 1 of at most 10 · reading 8 documents of 10")
	<-j.began
	close(j.gate)
	page := f.rest()
	lacks(t, "followed run", page, "Storing and reading your documents", "Storing "+tilde(dir)+" in notes", "n01.md (new)",
		"Round 2 of at most 10 · reading 2 documents of 2",
		"10 files stored. Claude read 10 documents; what it recorded waits on the Promote page.", "<dt>Rounds</dt><dd>2</dd>", "$0.2000 of $5.00")
	waitRun(t, h)

	jobs := j.seen()
	if len(jobs) != 2 {
		t.Fatalf("claude ran %d times", len(jobs))
	}
	for _, job := range jobs {
		if !slices.Equal(job.Tools, []string{"search", "read", "ingest", "remember"}) || job.Model != "sonnet" {
			t.Errorf("job = %+v", job)
		}
		for _, tool := range []string{"promote", "forget", "submit", "compact"} {
			if slices.Contains(job.Tools, tool) {
				t.Errorf("the learning job may call %s", tool)
			}
		}
	}
	if !strings.Contains(jobs[0].Prompt, `1. memo://doc/d01 (namespace "notes", file n01.md)`) || !strings.Contains(jobs[0].Prompt, "8. memo://doc/d08") || strings.Contains(jobs[0].Prompt, "memo://doc/d09") {
		t.Errorf("first prompt:\n%s", jobs[0].Prompt)
	}
	if !strings.Contains(jobs[1].Prompt, "1. memo://doc/d09") || !strings.Contains(jobs[1].Prompt, "2. memo://doc/d10") {
		t.Errorf("second prompt:\n%s", jobs[1].Prompt)
	}
	for path, file := range ledgerOf(t, h).Files {
		if file.Learned != 1 {
			t.Errorf("%s is not marked read: %+v", path, file)
		}
	}
	entries := rounds(t, h)
	if len(entries) != 2 || entries[0].Kind != asklog.KindLearn || entries[0].Question != "Learn from documents (round 1)" || entries[0].CostUSD == nil {
		t.Errorf("record = %+v", entries)
	}

	// Again: nothing changed, so nothing is read and claude does not run.
	for i := range kb.lines {
		kb.lines[i].Status = "unchanged"
	}
	page = h.follow("/tidy/documents", tidyForm("learn", "1")).rest()
	lacks(t, "second run", page, "0 files stored, 10 unchanged. Claude has read everything already.")
	if n := len(j.seen()); n != 2 {
		t.Errorf("claude ran again for nothing: %d runs", n)
	}

	// A file that changed is a new revision, and is read again; only it.
	kb.mu.Lock()
	kb.lines[4].Status, kb.lines[4].Revision, kb.lines[4].URI = "revised", 2, "memo://doc/d05b"
	kb.mu.Unlock()
	page = h.follow("/tidy/documents", tidyForm("learn", "1")).rest()
	lacks(t, "third run", page, "1 file stored, 9 unchanged. Claude read 1 document;")
	jobs = j.seen()
	if len(jobs) != 3 || !strings.Contains(jobs[2].Prompt, "1. memo://doc/d05b") || strings.Contains(jobs[2].Prompt, "2. memo://") {
		t.Fatalf("third run's prompt:\n%s", jobs[len(jobs)-1].Prompt)
	}
	if f := ledgerOf(t, h).Files[filepath.Join(dir, "n05.md")]; f.Learned != 2 || f.Doc != "memo://doc/d05b" {
		t.Errorf("ledger entry = %+v", f)
	}
}

// A round that fails or is stopped leaves its documents unread, so they
// are read next time; what was stored stays stored.
func TestTidyDocsFailedRoundIsReadAgain(t *testing.T) {
	h, _, j, _ := docsHarness(t, 3)
	h.enter(tidyPath("/tidy/documents"))
	j.err = errors.New("claude: Reached maximum number of turns (60)")
	page := h.follow("/tidy/documents", tidyForm("learn", "1")).rest()
	lacks(t, "failed run", page, "The run did not finish.", "Reached maximum number of turns", "<dt>Done</dt><dd>0 · 3 left</dd>")
	for path, file := range ledgerOf(t, h).Files {
		if file.Learned != 0 || file.Doc == "" {
			t.Errorf("%s after a failed round: %+v", path, file)
		}
	}

	j.err = nil
	j.gate, j.began = make(chan struct{}), make(chan struct{}, 1)
	f := h.follow("/tidy/documents", tidyForm("learn", "1"))
	f.until("Round 1")
	<-j.began
	if _, body := h.post("/tidy/stop", tidyForm("from", "documents")); !strings.Contains(body, "Stopped from the window.") || !strings.Contains(body, "Your documents in") {
		t.Errorf("stop:\n%s", body)
	}
	f.rest()
	waitRun(t, h)
	if led := ledgerOf(t, h); len(led.Files) != 3 || len(led.unread()) != 3 {
		t.Errorf("ledger after a stop: %+v", led.Files)
	}
	_, body := h.get(h.s.Origin() + tidyPath("/tidy/documents"))
	lacks(t, "page after a stop", body, `<td class="n">3</td><td class="n">3</td>`)
}

// Without a folder, with a folder that is gone, or without Claude Code,
// the page says what is missing.
func TestTidyDocsCannotStart(t *testing.T) {
	h, kb, j, dir := docsHarness(t, 2)
	h.s.d.FindClaude = func(string) (string, error) { return "", errors.New("Claude Code (claude) not found") }
	body := h.enter(tidyPath("/tidy/documents"))
	lacks(t, "page without claude", body, `<button class="primary" disabled>Store and read</button>`, "Claude Code (claude) not found", `<button>Store</button>`)
	if _, body := h.post("/tidy/documents", tidyForm("learn", "1")); !strings.Contains(body, "The run did not start.") {
		t.Errorf("reading without claude:\n%s", body)
	}
	// Storing needs no model.
	lacks(t, "storing without claude", h.follow("/tidy/documents", tidyForm()).rest(), "2 files stored.")
	waitRun(t, h)

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_, body = h.get(h.s.Origin() + tidyPath("/tidy/documents"))
	lacks(t, "page with a folder that is gone", body, "This folder is not there now. What was stored from it stays.")
	page := h.follow("/tidy/documents", tidyForm()).rest()
	lacks(t, "storing a folder that is gone", page, "The folder is not there; it was left out", "0 files stored, 1 failed.")
	waitRun(t, h)
	if len(ledgerOf(t, h).Files) != 2 {
		t.Error("a folder that is gone emptied the ledger")
	}

	if err := (&config.Config{}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	_, body = h.get(h.s.Origin() + tidyPath("/tidy/documents"))
	lacks(t, "page without folders", body, "No folder is set up for this knowledge base yet.", `href="/settings?tab=tidy">Add a folder…</a>`)
	if _, body := h.post("/tidy/documents", tidyForm()); !strings.Contains(body, "Add one in the Tidy settings.") {
		t.Errorf("storing without folders:\n%s", body)
	}
	if n := len(j.seen()); n != 0 {
		t.Errorf("claude ran %d times", n)
	}
	_ = kb
}

// The ledger survives a file that cannot be read, and refuses a name that
// is no knowledge base.
func TestLedger(t *testing.T) {
	home := t.TempDir()
	l, err := loadLedger(home, "work")
	if err != nil || len(l.Files) != 0 {
		t.Fatalf("a missing ledger: %+v %v", l, err)
	}
	l.Files["/n/a.md"] = ledgerFile{Doc: "memo://doc/1", Revision: 2, Learned: 1}
	l.Files["/n/b.md"] = ledgerFile{Doc: "memo://doc/2", Revision: 1, Learned: 1}
	l.Files["/n/c.md"] = ledgerFile{Revision: 1}
	if err := l.save(home, "work"); err != nil {
		t.Fatal(err)
	}
	back, err := loadLedger(home, "work")
	if err != nil || len(back.Files) != 3 {
		t.Fatalf("read back: %+v %v", back, err)
	}
	if u := back.unread(); len(u) != 1 || u[0].Path != "/n/a.md" {
		t.Errorf("unread = %+v", u)
	}
	if info, err := os.Stat(ledgerPath(home, "work")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("ledger file: %v %v", info, err)
	}
	if err := os.WriteFile(ledgerPath(home, "work"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := loadLedger(home, "work"); err == nil || l == nil || len(l.Files) != 0 {
		t.Errorf("a broken ledger: %+v %v", l, err)
	}
	if _, err := loadLedger(home, "../etc"); err == nil {
		t.Error("a path was taken for a knowledge-base name")
	}
}

// A stored file that is no longer in its folder is listed; it is forgotten
// only when asked, one file at a time, and never while it is there.
func TestTidyDocsGoneFiles(t *testing.T) {
	h, kb, _, dir := docsHarness(t, 3)
	h.enter(tidyPath("/tidy/documents"))
	h.follow("/tidy/documents", tidyForm()).rest()
	waitRun(t, h)
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy/documents")); strings.Contains(body, "No longer in their folder") {
		t.Fatalf("files that are there are listed as gone:\n%s", body)
	}

	gone1, gone2, there := filepath.Join(dir, "n01.md"), filepath.Join(dir, "n02.md"), filepath.Join(dir, "n03.md")
	for _, p := range []string{gone1, gone2} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	_, body := h.get(h.s.Origin() + tidyPath("/tidy/documents"))
	lacks(t, "page with files gone", body, "No longer in their folder", `<span class="kb">n01.md</span>`, `<span class="kb">n02.md</span>`,
		`<button name="do" value="forget"`, `<button name="do" value="keep"`)
	if strings.Contains(body, `<span class="kb">n03.md</span>`) {
		t.Error("a file that is there is listed as gone")
	}

	act := func(path, do string) string {
		t.Helper()
		code, body := h.post("/tidy/documents/gone", tidyForm("path", path, "do", do))
		if code != 200 {
			t.Fatalf("%s %s: %d", do, path, code)
		}
		return body
	}
	// A file that is there, one never stored, and no choice: nothing happens.
	lacks(t, "forgetting a file that is there", act(there, "forget"), "n03.md is in its folder again. Nothing was forgotten.")
	lacks(t, "forgetting an unknown file", act("/etc/passwd", "forget"), "That file is not one MemoRS Tray stored.")
	lacks(t, "no choice", act(gone1, ""), "Choose what to do with the file.")
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "forget") {
			t.Fatalf("something was forgotten unasked: %v", kb.seen())
		}
	}

	lacks(t, "after forgetting", act(gone1, "forget"), "n01.md is forgotten in the knowledge base.")
	if !slices.Contains(kb.seen(), "forget memo://doc/d01 because the file was deleted: "+gone1) {
		t.Errorf("calls = %v", kb.seen())
	}
	body = act(gone2, "keep")
	lacks(t, "after keeping", body, "n02.md stays in the knowledge base, and is not listed any more.")
	if strings.Contains(body, "No longer in their folder") {
		t.Error("the list is still shown though it is empty")
	}
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "forget memo://doc/d02") {
			t.Error("a kept file was forgotten")
		}
	}
	if led := ledgerOf(t, h); len(led.Files) != 1 || led.Files[there].Doc == "" {
		t.Errorf("ledger = %+v", led.Files)
	}

	// A folder that is missing as a whole says nothing about its files.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy/documents")); strings.Contains(body, "No longer in their folder") {
		t.Error("the files of a missing folder are offered for forgetting")
	}
}
