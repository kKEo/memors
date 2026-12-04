package setup

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
	"github.com/kKEo/memors/tray/internal/menu"
)

// TestLiveTidy runs the Tidy window for real: a memors-mcp server in a
// temporary home, the real command line, and the real Claude Code. It
// stores a folder, has Claude write the pages a compaction asks for, and
// has it read the documents. It spends real money (well under a dollar),
// so it is switched on by MEMORS_TRAY_LIVE_CLAUDE=1 and
// MEMORS_TRAY_E2E_BIN, the path of a memors-mcp built from this
// repository. MEMORS_TRAY_LIVE_MODEL names the model (default: the Tidy
// default).
func TestLiveTidy(t *testing.T) {
	bin := os.Getenv("MEMORS_TRAY_E2E_BIN")
	if os.Getenv("MEMORS_TRAY_LIVE_CLAUDE") != "1" || bin == "" {
		t.Skip("set MEMORS_TRAY_LIVE_CLAUDE=1 and MEMORS_TRAY_E2E_BIN to run this against the real Claude Code")
	}
	claude, err := ask.Binary("")
	if err != nil {
		t.Skip(err)
	}
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	// Documents that mention the same things in several places, so that a
	// compaction has pages to propose.
	notes := filepath.Join(t.TempDir(), "notes")
	for name, body := range map[string]string{
		"ledger.md":  "# Ledger Store\n\nThe Ledger Store is an append-only log of payments. Every write to the Ledger Store carries an idempotency key.\n\n## Retention\n\nThe Ledger Store keeps entries for seven years.\n",
		"payouts.md": "# Payout Scheduler\n\nThe Payout Scheduler reads the Ledger Store every night at 02:00 UTC and pays out balances above 10 EUR.\n\nThe Payout Scheduler retries a failed payout three times.\n",
		"refunds.md": "# Refund Service\n\nThe Refund Service writes a reversing entry to the Ledger Store. A refund is accepted within 30 days of purchase.\n\nThe Refund Service notifies the Payout Scheduler when a refund lowers a balance.\n",
		"runbook.md": "# Runbook\n\nWhen the Payout Scheduler stalls, restart it and check the Ledger Store for a gap in sequence numbers.\n\nThe Refund Service can be paused without affecting the Ledger Store.\n",
		"oncall.md":  "# On call\n\nThe on-call engineer owns the Ledger Store, the Payout Scheduler and the Refund Service during their shift.\n",
	} {
		if err := os.MkdirAll(notes, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(notes, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	srv := exec.CommandContext(ctx, bin, "serve", "--http", addr)
	srv.Env = append(os.Environ(), "MEMORS_HOME="+h.home, "MEMORS_KB=work")
	out := &syncBuf{}
	srv.Stdout, srv.Stderr = out, out
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := "http://" + addr
	var snap live.Snapshot
	for i := 0; i < 150; i++ {
		if resp, err := http.Get(base + "/live.json"); err == nil {
			err = json.NewDecoder(resp.Body).Decode(&snap)
			resp.Body.Close()
			if err == nil && snap.KBPath != "" {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if snap.KBPath == "" {
		t.Fatalf("the server did not come up:\n%s", out.String())
	}

	// The window's own dependencies, all real.
	model := os.Getenv("MEMORS_TRAY_LIVE_MODEL")
	if err := (&config.Config{Tidy: &config.Tidy{Model: model, Rounds: 3, MaxBudgetUSD: 1.5,
		Folders: []config.Folder{{KB: "work", Path: notes, Namespace: "payments"}}}}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	runner := &ask.Runner{Logf: t.Logf, Options: func() (ask.Options, error) { return ask.Options{Binary: claude}, nil }}
	h.s.d.Job = runner.Job
	h.s.d.FindClaude = func(string) (string, error) { return claude, nil }
	h.s.d.FindMemors = func(string) (string, error) { return bin, nil }
	h.s.d.MemorsVersion = func(context.Context, string) (string, error) { return snap.Version, nil }
	h.s.d.KB = func(bin, kb string, env map[string]string) KB {
		return &kbcli.Client{Bin: bin, Home: h.home, KB: kb, Base: os.Environ(), Env: env}
	}
	h.c.Timeout = 0 // a followed run takes as long as claude does
	h.mu.Lock()
	h.servers = map[string]menu.ServerView{tidyServer: {Key: tidyServer, KB: "work", URL: base, State: menu.Running, Snapshot: &snap}}
	h.mu.Unlock()

	// Documents: store, and have claude read.
	body := h.enter(tidyPath("/tidy/documents"))
	lacks(t, "documents page", body, "payments", `<button class="primary">Store and read</button>`)
	page := h.follow("/tidy/documents", tidyForm("learn", "1")).rest()
	t.Logf("store and read:\n%s", between(page, `<div class="runlog">`, "</main>"))
	run := waitLong(t, h)
	if run.Err != "" || run.Stopped {
		t.Fatalf("store and read: %+v", run)
	}
	lacks(t, "after store and read", page, "5 files stored.", "Claude read 5 documents")
	kb := &kbcli.Client{Bin: bin, Home: h.home, KB: "work", Base: os.Environ()}
	facts, err := kb.Facts(ctx, "payments", "agent", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("claude recorded %d facts; the first: %+v", len(facts), first(facts))
	if len(facts) == 0 {
		t.Error("claude read five documents and recorded no fact")
	}
	cited := 0
	for _, f := range facts {
		if f.Trust != "agent" {
			t.Errorf("a fact claude recorded is at trust %s", f.Trust)
		}
		if f.Evidence != nil {
			cited++
		}
	}
	t.Logf("%d of %d facts cite a passage", cited, len(facts))
	// Your files are still yours, unchanged.
	sum, err := kb.Ingest(ctx, notes, kbcli.IngestOptions{Namespace: "payments", Exts: docExts}, nil)
	if err != nil || sum.Written != 0 || sum.Unchanged != 5 {
		t.Errorf("after claude read them, storing again: %+v %v", sum, err)
	}

	// Compact: claude writes what the knowledge base asks for.
	before, err := kb.Items(ctx, "payments", kbcli.WriterKinds, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d items to write before the compaction", len(before.Items))
	if len(before.Items) == 0 {
		t.Skip("the knowledge base proposes nothing to write for these documents")
	}
	page = h.follow("/tidy/compact", tidyForm("ns", "payments")).rest()
	t.Logf("compaction:\n%s", between(page, `<div class="runlog">`, "</main>"))
	run = waitLong(t, h)
	t.Logf("compaction: %+v", run)
	if run.Err != "" {
		t.Fatalf("compaction failed: %s", run.Err)
	}
	if run.Did == 0 {
		t.Errorf("the compaction closed no item: %+v", run)
	}
	pages := exec.CommandContext(ctx, bin, "pages", "ls", "--json")
	pages.Env = append(os.Environ(), "MEMORS_HOME="+h.home, "MEMORS_KB=work")
	if b, err := pages.Output(); err != nil || !strings.Contains(string(b), "memo://page/") {
		t.Errorf("no page was written: %v\n%s", err, b)
	} else {
		t.Logf("pages:\n%s", b)
	}
	entries := rounds(t, h)
	total := 0.0
	for _, e := range entries {
		if e.CostUSD != nil {
			total += *e.CostUSD
		}
	}
	t.Logf("%d rounds in the record, $%.4f in all", len(entries), total)
	if t.Failed() {
		t.Logf("server log:\n%s", out.String())
	}
}

// waitLong waits for the run on "work" to be over, as long as claude takes.
func waitLong(t *testing.T, h *harness) runView {
	t.Helper()
	deadline := time.Now().Add(15 * time.Minute)
	for time.Now().Before(deadline) {
		if run := h.s.runOf("work"); run != nil && run.over() {
			h.s.mu.Lock()
			defer h.s.mu.Unlock()
			return run.view()
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the run never ended")
	return runView{}
}

func between(s, from, to string) string {
	if i := strings.Index(s, from); i >= 0 {
		s = s[i:]
	}
	if i := strings.LastIndex(s, to); i >= 0 {
		s = s[:i]
	}
	return s
}

func first(facts []kbcli.Fact) any {
	if len(facts) == 0 {
		return nil
	}
	return facts[0].Statement
}

// syncBuf collects a process's output while it is still writing.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
