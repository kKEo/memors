package ask

import (
	"cmp"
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

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	base, log := liveServer(ctx, t, bin, "scratch")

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

// liveServer starts memors-mcp (bin) on a free loopback port, with an
// empty knowledge base kb in a home of its own, and waits for it to answer.
func liveServer(ctx context.Context, t *testing.T, bin, kb string) (string, *lockedLog) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	srv := exec.CommandContext(ctx, bin, "serve", "--http", addr)
	srv.Env = append(os.Environ(), "MEMORS_HOME="+t.TempDir(), "MEMORS_KB="+kb)
	log := &lockedLog{}
	srv.Stdout, srv.Stderr = log, log
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := "http://" + addr
	for i := 0; i < 150; i++ {
		if resp, err := http.Get(base + "/live.json"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return base, log
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("the server did not come up:\n%s", log.String())
	return "", nil
}

// TestLiveAskAny asks the real Claude Code a question with two knowledge
// bases and the web, and one with no sources, to see that each source's
// tools are there and named as such, that the knowledge bases offer their
// read-only tools only, and that with no sources claude has no tools. It
// is switched on as TestLiveJobTools is; MEMORS_TRAY_LIVE_WEB=0 leaves the
// web out, for a sign-in without web search.
func TestLiveAskAny(t *testing.T) {
	bin := os.Getenv("MEMORS_TRAY_E2E_BIN")
	if os.Getenv("MEMORS_TRAY_LIVE_CLAUDE") != "1" || bin == "" {
		t.Skip("set MEMORS_TRAY_LIVE_CLAUDE=1 and MEMORS_TRAY_E2E_BIN to run this against the real Claude Code")
	}
	claude, err := Binary("")
	if err != nil {
		t.Skip(err)
	}
	model := cmp.Or(os.Getenv("MEMORS_TRAY_LIVE_MODEL"), "haiku")
	web := os.Getenv("MEMORS_TRAY_LIVE_WEB") != "0"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	workURL, workLog := liveServer(ctx, t, bin, "work")
	homeURL, homeLog := liveServer(ctx, t, bin, "home")
	r := &Runner{Logf: t.Logf, Options: func() (Options, error) {
		return Options{Binary: claude, Model: model, MaxTurns: 10, Timeout: 3 * time.Minute, MaxBudgetUSD: 0.5}, nil
	}}

	src := Sources{KBs: []NamedServer{
		{Key: workURL, Label: "work", Server: Server{URL: workURL}},
		{Key: homeURL, Label: "home", Server: Server{URL: homeURL}},
	}, Web: web}
	prompt := `Call the status tool of each knowledge base once. `
	if web {
		prompt += `Then search the web once for "Model Context Protocol". `
	}
	prompt += `Finally answer with one line: TOOLS: followed by the names of every tool available to you, separated by commas.`
	var events []Event
	a, err := r.AskAny(ctx, src, prompt, nil, func(e Event) {
		if e.Tool != "" {
			events = append(events, e)
		}
	})
	if err != nil {
		t.Fatalf("ask: %v\nanswer so far: %+v", err, a)
	}
	t.Logf("events %+v; $%.4f; answer:\n%s", events, a.Cost, a.Text)
	went := map[string]bool{}
	for _, e := range events {
		went[e.Source] = true
	}
	for _, want := range []string{workURL, homeURL} {
		if !went[want] {
			t.Errorf("no tool call went to %s: %+v", want, events)
		}
	}
	if web && !went[WebSource] {
		t.Errorf("no tool call went to the web: %+v", events)
	}
	listed := strings.ToLower(a.Text)
	if i := strings.Index(listed, "tools:"); i >= 0 {
		listed = listed[i:]
	}
	for _, denied := range []string{"ingest", "remember", "forget", "promote", "compact", "submit"} {
		if strings.Contains(listed, "__"+denied) {
			t.Errorf("claude lists %s among its tools:\n%s", denied, a.Text)
		}
	}
	if !strings.Contains(workLog.String(), "status") || !strings.Contains(homeLog.String(), "status") {
		t.Errorf("a server's log does not show the status call:\nwork:\n%s\nhome:\n%s", workLog.String(), homeLog.String())
	}

	// No sources: no tools.
	var called []Event
	a, err = r.AskAny(ctx, Sources{}, `Answer with one line: TOOLS: followed by the names of every tool available to you, or "none".`, nil, func(e Event) {
		if e.Tool != "" {
			called = append(called, e)
		}
	})
	if err != nil {
		t.Fatalf("model only: %v", err)
	}
	t.Logf("model only:\n%s", a.Text)
	if len(called) > 0 || strings.Contains(strings.ToLower(a.Text), "mcp__") {
		t.Errorf("model only called %+v, answered %q", called, a.Text)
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
