package kbcli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestE2ERealMemors runs the Tidy window's commands against a real
// memors-mcp and a knowledge base in a temporary home: storing a folder
// twice, the counts, a contradiction decided, a fact promoted, a document
// forgotten. It is switched on by MEMORS_TRAY_E2E_BIN, the path of a
// memors-mcp built from this repository:
//
//	go build -o /tmp/memors-mcp ./cmd/memors-mcp
//	cd tray && MEMORS_TRAY_E2E_BIN=/tmp/memors-mcp go test ./internal/kbcli/ -run E2E -v
//
// It needs no network: no embedding model is loaded.
func TestE2ERealMemors(t *testing.T) {
	bin := os.Getenv("MEMORS_TRAY_E2E_BIN")
	if bin == "" {
		t.Skip("set MEMORS_TRAY_E2E_BIN to a memors-mcp binary to run this")
	}
	home := t.TempDir()
	// A model that does not exist: nothing is downloaded, the files are
	// stored and their vectors are left for later, as on a machine that is
	// offline.
	c := &Client{Bin: bin, Home: home, KB: "scratch", Base: os.Environ(), Env: map[string]string{"MEMORS_MODEL": "not-a-model"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// memors runs a command the Tidy window has no part in: what an agent
	// or a terminal did before the window was opened.
	memors := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = c.env()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("memors-mcp %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}

	dir := filepath.Join(t.TempDir(), "notes")
	if err := os.MkdirAll(filepath.Join(dir, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"deadlines.md":        "# Deadlines\n\nCalls time out after five seconds unless a deadline is set.\n",
		"retries.txt":         "Retries back off exponentially, starting at one hundred milliseconds.\n",
		"empty.md":            "\n",
		".obsidian/app.md":    "# Not a note\n",
		"picture.png":         "not text",
		"sub/interceptors.md": "# Interceptors\n\nInterceptors run in the order they were registered.\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Storing the folder: three documents, the empty file skipped; again:
	// nothing is written.
	opts := IngestOptions{Namespace: "notes", Tags: []string{"mine"}, Exts: []string{"md", "markdown", "txt"}, MaxBytes: 2 << 20}
	var lines []IngestLine
	sum, err := c.Ingest(ctx, dir, opts, func(l IngestLine) { lines = append(lines, l) })
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if sum.Written != 3 || sum.Skipped != 1 || sum.Failed != 0 || len(lines) != 4 {
		t.Fatalf("first store: %+v\n%+v", sum, lines)
	}
	docs := map[string]string{}
	for _, l := range lines {
		if l.Status == "new" {
			if !strings.HasPrefix(l.SourceURI, "file:///") || !strings.HasPrefix(l.URI, "memo://doc/") || l.Revision != 1 {
				t.Errorf("line = %+v", l)
			}
			docs[filepath.Base(l.Path)] = l.URI
		}
	}
	sum, err = c.Ingest(ctx, dir, opts, nil)
	if err != nil || sum.Written != 0 || sum.Unchanged != 3 {
		t.Fatalf("second store: %+v %v", sum, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "retries.txt"), []byte("Retries back off exponentially, starting at two hundred milliseconds.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines = nil
	sum, err = c.Ingest(ctx, dir, opts, func(l IngestLine) { lines = append(lines, l) })
	if err != nil || sum.Written != 1 || sum.Unchanged != 2 {
		t.Fatalf("store after an edit: %+v %v", sum, err)
	}
	for _, l := range lines {
		if filepath.Base(l.Path) == "retries.txt" && (l.Status != "revised" || l.Revision != 2) {
			t.Errorf("the edited file: %+v", l)
		}
	}

	// Two facts that disagree, and one an agent recorded.
	memors("remember", "The default deadline is 5 seconds.", "--ns", "notes", "--about", "default deadline", "--evidence", "memo://chunk/1", "--no-model")
	out := memors("remember", "The default deadline is 30 seconds.", "--ns", "notes", "--about", "default deadline", "--no-model")
	second := "memo://" + strings.Fields(strings.SplitN(out, "memo://", 2)[1])[0]
	out = memors("remember", "Interceptors run in registration order.", "--ns", "notes", "--about", "interceptors", "--no-model")
	agentFact := "memo://" + strings.Fields(strings.SplitN(out, "memo://", 2)[1])[0]
	memors("trust", "demote", agentFact, "--to", "agent")

	// The counts, before and after looking for work.
	ns, err := c.Summary(ctx)
	if err != nil || len(ns) != 1 || ns[0].Namespace != "notes" {
		t.Fatalf("summary: %+v %v", ns, err)
	}
	if ns[0].Facts["agent"] != 1 || ns[0].Facts["user"] != 2 || ns[0].Count(DecisionKinds) != 0 {
		t.Errorf("before a scan: %+v", ns[0])
	}
	if l, err := c.Items(ctx, "notes", DecisionKinds, false); err != nil || len(l.Items) != 0 {
		t.Fatalf("listing without a scan wrote items: %+v %v", l, err)
	}
	l, err := c.Items(ctx, "notes", DecisionKinds, true)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	var conflict *Item
	for i := range l.Items {
		if l.Items[i].Kind == "conflict" {
			conflict = &l.Items[i]
		}
	}
	if conflict == nil {
		t.Fatalf("the two facts were not found to disagree: %+v", l.Items)
	}
	var payload Conflict
	if err := json.Unmarshal(conflict.Payload, &payload); err != nil || payload.A.URI == "" || payload.B.URI == "" || payload.Rule == "" {
		t.Fatalf("conflict payload: %+v %v", payload, err)
	}
	if ev, ok := l.Evidence["memo://chunk/1"]; !ok || ev.Text == "" || ev.Title == "" {
		t.Errorf("the passage behind the first fact is missing: %+v", l.Evidence)
	}
	if ns, _ = c.Summary(ctx); len(ns) != 1 || ns[0].Open["conflict"] != 1 {
		t.Errorf("after a scan: %+v", ns)
	}

	// A decision, as the person: the second fact is kept.
	rep, err := c.Submit(ctx, conflict.ID, Decision{Keep: second, Reason: "the newer note says thirty"})
	if err != nil || !rep.Applied || rep.Kind != "conflict" {
		t.Fatalf("submit: %+v %v", rep, err)
	}
	if l, _ := c.Items(ctx, "notes", DecisionKinds, false); len(l.Items) != 0 {
		t.Errorf("the decided item is still open: %+v", l.Items)
	}

	// The agent's fact is listed for review, and promoted to user; a fact
	// that is not at agent trust is left alone.
	facts, err := c.Facts(ctx, "notes", "agent", 26, 0)
	if err != nil || len(facts) != 1 || facts[0].URI != agentFact {
		t.Fatalf("agent facts: %+v %v", facts, err)
	}
	res, err := c.Promote(ctx, []string{agentFact, second, "memo://fact/nope"}, "user", "agent")
	if err != nil || len(res) != 3 {
		t.Fatalf("promote: %+v %v", res, err)
	}
	if !res[0].Applied || res[0].From != "agent" || res[1].Applied || res[1].Skipped == "" || res[2].Error == "" {
		t.Errorf("promotion results: %+v", res)
	}
	if facts, _ := c.Facts(ctx, "notes", "agent", 26, 0); len(facts) != 0 {
		t.Errorf("a promoted fact is still at agent trust: %+v", facts)
	}

	// A file that was deleted: its document is forgotten when asked.
	doc := docs["interceptors.md"]
	if doc == "" {
		t.Fatalf("no document for interceptors.md: %v", docs)
	}
	if err := c.Forget(ctx, doc, "the file was deleted"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if out, err := exec.CommandContext(ctx, bin, "read", doc).CombinedOutput(); err == nil {
		t.Errorf("the forgotten document still reads:\n%s", out)
	}
	// What failed is worded as memors-mcp worded it.
	if _, err := c.Submit(ctx, "no-such-item", Decision{Skip: true}); err == nil || !strings.HasPrefix(err.Error(), "memors-mcp submit: ") {
		t.Errorf("a failing submit: %v", err)
	}
}
