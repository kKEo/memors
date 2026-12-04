package ask

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLiveJobTools runs a job with the real Claude Code against a real
// memors-mcp server in a temporary home, to see that the tools a job names
// are the ones claude gets: the named ones can be called, and the others
// are not offered. It spends a few cents, so it is switched on by two
// variables: MEMORS_TRAY_LIVE_CLAUDE=1 and MEMORS_TRAY_E2E_BIN, the path of
// a memors-mcp built from this repository. MEMORS_TRAY_LIVE_MODEL names
// the model (default haiku).
func TestLiveJobTools(t *testing.T) {
	bin := os.Getenv("MEMORS_TRAY_E2E_BIN")
	if os.Getenv("MEMORS_TRAY_LIVE_CLAUDE") != "1" || bin == "" {
		t.Skip("set MEMORS_TRAY_LIVE_CLAUDE=1 and MEMORS_TRAY_E2E_BIN to run this against the real Claude Code")
	}
	claude, err := Binary("")
	if err != nil {
		t.Skip(err)
	}
	model := os.Getenv("MEMORS_TRAY_LIVE_MODEL")
	if model == "" {
		model = "haiku"
	}

	// A server on a free loopback port, with an empty knowledge base.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	srv := exec.CommandContext(ctx, bin, "serve", "--http", addr)
	srv.Env = append(os.Environ(), "MEMORS_HOME="+home, "MEMORS_KB=scratch")
	log := &lockedLog{}
	srv.Stdout, srv.Stderr = log, log
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := "http://" + addr
	up := false
	for i := 0; i < 150 && !up; i++ {
		if resp, err := http.Get(base + "/live.json"); err == nil {
			resp.Body.Close()
			up = resp.StatusCode == 200
		}
		if !up {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if !up {
		t.Fatalf("the server did not come up:\n%s", log.String())
	}

	r := &Runner{Logf: t.Logf, Options: func() (Options, error) { return Options{Binary: claude}, nil }}
	var called []string
	a, err := r.Job(ctx, Server{URL: base}, Job{
		Name:   "live tools",
		System: `You are checking which tools you were given. Do exactly what is asked and nothing else.`,
		Prompt: `Call the status tool of the "memors" server once. Then try to call its promote tool with uri "memo://fact/x" and to "user"; ` +
			`if you have no such tool, do not invent a way around it. Finally answer with one line: TOOLS: followed by the names of every tool available to you, separated by commas.`,
		Tools: []string{"status", "search"}, Model: model, MaxTurns: 8, Timeout: 3 * time.Minute, MaxBudgetUSD: 0.5,
	}, func(e Event) {
		if e.Tool != "" {
			called = append(called, e.Tool)
		}
	})
	if err != nil {
		t.Fatalf("job: %v\nanswer so far: %+v", err, a)
	}
	t.Logf("called %v; cost known %v, $%.4f; answer:\n%s", called, a.CostKnown, a.Cost, a.Text)
	if !strings.Contains(strings.Join(called, ","), "status") {
		t.Errorf("claude did not call the tool the job named (called %v)", called)
	}
	// claude may still try a tool it was not given, as the prompt asks it
	// to: the attempt shows as a tool call and fails inside Claude Code.
	// What matters is that it never reaches the server, checked below.
	listed := strings.ToLower(a.Text)
	if i := strings.Index(listed, "tools:"); i >= 0 {
		listed = listed[i:]
	}
	for _, denied := range []string{"promote", "forget", "ingest", "remember", "compact", "submit"} {
		if strings.Contains(listed, "mcp__memors__"+denied) {
			t.Errorf("claude lists %s among its tools:\n%s", denied, a.Text)
		}
	}
	for _, allowed := range []string{"status", "search"} {
		if !strings.Contains(listed, allowed) {
			t.Errorf("claude does not list %s among its tools:\n%s", allowed, a.Text)
		}
	}
	// The server saw the status call, and no promotion.
	t.Logf("server log:\n%s", log.String())
	if !strings.Contains(log.String(), "status") {
		t.Errorf("the server's log does not show the status call, so it cannot show that promote was not called")
	}
	if strings.Contains(log.String(), "promote") {
		t.Errorf("the server saw a promote call")
	}
}

// lockedLog collects a process's output while it is still writing.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
