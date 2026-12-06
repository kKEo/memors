package kbcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeMemors writes a memors-mcp that records its arguments and the
// environment that matters, then runs script.
func fakeMemors(t *testing.T, script string) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	rec := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "memors-mcp")
	body := "#!/bin/sh\n" +
		"echo \"$MEMORS_HOME|$MEMORS_KB|$MEMORS_MODEL|$MEMORS_HTTP_ADDR|$*\" >> '" + rec + "'\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Client{Bin: bin, Home: "/home/x", KB: "notes",
		Base: []string{"PATH=" + os.Getenv("PATH"), "MEMORS_KB=other", "MEMORS_HTTP_ADDR=1.2.3.4:1", "MEMORS_MODEL=from-shell"},
		Env:  map[string]string{"MEMORS_MODEL": "potion", "MEMORS_HOME": "/elsewhere"}}
	return c, rec
}

func calls(t *testing.T, rec string) []string {
	t.Helper()
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// The command gets this knowledge base and tray.json's settings, and
// nothing inherited that would point it at another one.
func TestEnvironment(t *testing.T) {
	c, rec := fakeMemors(t, `echo '{"namespaces":[{"namespace":"default","open":{"page":2,"conflict":1},"findings":{"missing-page":2},"facts":{"agent":3,"user":1}}]}'`)
	ns, err := c.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 1 || ns[0].Count(WriterKinds) != 2 || ns[0].Count(DecisionKinds) != 1 || ns[0].Facts["agent"] != 3 {
		t.Fatalf("summary = %+v", ns)
	}
	if got := calls(t, rec); len(got) != 1 || got[0] != "/home/x|notes|potion||tidy --json" {
		t.Fatalf("call = %q", got)
	}
}

func TestItemsArguments(t *testing.T) {
	c, rec := fakeMemors(t, `echo '{"items":[{"id":"7","namespace":"default","kind":"conflict","subject":"s","payload":{"subject":{"canonical":"deadline"},"a":{"uri":"memo://fact/a","statement":"five","trust":"agent","evidence_uri":"memo://chunk/1"},"b":{"uri":"memo://fact/b","statement":"thirty","trust":"user"},"rule":"keep b"}}],"evidence":{"memo://chunk/1":{"uri":"memo://chunk/1","title":"Deadlines","text":"five seconds"}}}'`)
	l, err := c.Items(context.Background(), "default", DecisionKinds, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 1 || l.Items[0].Kind != "conflict" || l.Evidence["memo://chunk/1"].Title != "Deadlines" {
		t.Fatalf("listing = %+v", l)
	}
	if _, err := c.Items(context.Background(), "", nil, true); err != nil {
		t.Fatal(err)
	}
	got := calls(t, rec)
	if !strings.HasSuffix(got[0], "|compact --json --evidence --no-scan --ns default --kinds conflict,merge,duplicate") {
		t.Errorf("list call = %q", got[0])
	}
	if !strings.HasSuffix(got[1], "|compact --json --evidence") {
		t.Errorf("scan call = %q", got[1])
	}
}

func TestSubmitArguments(t *testing.T) {
	c, rec := fakeMemors(t, `echo '{"item_id":"7","kind":"conflict","applied":true}'`)
	ctx := context.Background()
	yes, no := true, false
	for _, d := range []Decision{{Keep: "memo://fact/b", Reason: "newer"}, {Accept: &yes}, {Accept: &no}, {Skip: true}, {Reviewed: true}} {
		rep, err := c.Submit(ctx, "7", d)
		if err != nil || !rep.Applied || rep.ItemID != "7" {
			t.Fatalf("%+v: %+v %v", d, rep, err)
		}
	}
	if _, err := c.Submit(ctx, "7", Decision{}); err == nil {
		t.Error("an empty decision ran a command")
	}
	want := []string{"submit 7 --json --keep memo://fact/b --reason newer", "submit 7 --json --accept", "submit 7 --json --reject", "submit 7 --json --skip", "submit 7 --json"}
	got := calls(t, rec)
	if len(got) != len(want) {
		t.Fatalf("calls = %q", got)
	}
	for i, w := range want {
		if !strings.HasSuffix(got[i], "|"+w) {
			t.Errorf("call %d = %q, want %q", i, got[i], w)
		}
	}
}

// A promotion that fails for one address still reports every address.
func TestPromoteReportsEachAddress(t *testing.T) {
	c, rec := fakeMemors(t, `echo '[{"uri":"memo://fact/a","from":"agent","to":"user","applied":true},{"uri":"memo://fact/b","to":"user","applied":false,"error":"not found"}]'
echo 'fatal: 1 of 2 addresses failed' >&2
exit 1`)
	res, err := c.Promote(context.Background(), []string{"memo://fact/a", "memo://fact/b"}, "user", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || !res[0].Applied || res[1].Error != "not found" {
		t.Fatalf("results = %+v", res)
	}
	if got := calls(t, rec); !strings.HasSuffix(got[0], "|trust promote memo://fact/a memo://fact/b --to user --json --if-trust agent") {
		t.Errorf("call = %q", got[0])
	}
	if res, err := c.Promote(context.Background(), nil, "user", "agent"); res != nil || err != nil {
		t.Errorf("promoting nothing = %v, %v", res, err)
	}
}

func TestFactsArguments(t *testing.T) {
	c, rec := fakeMemors(t, `echo '[{"id":"a","uri":"memo://fact/a","statement":"one","trust":"agent","evidence":{"uri":"memo://chunk/1","title":"T","text":"proof"}}]'`)
	facts, err := c.Facts(context.Background(), "default", "agent", 26, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Evidence == nil || facts[0].Evidence.Text != "proof" {
		t.Fatalf("facts = %+v", facts)
	}
	if got := calls(t, rec); !strings.HasSuffix(got[0], "|facts ls --json --evidence --limit 26 --offset 50 --ns default --trust agent") {
		t.Errorf("call = %q", got[0])
	}
}

// A failed command is worded as memors-mcp worded it.
func TestFailureIsTheLastLineOfStderr(t *testing.T) {
	c, _ := fakeMemors(t, `echo 'warning: something' >&2
echo 'fatal: knowledge base "notes" does not exist' >&2
exit 1`)
	_, err := c.Summary(context.Background())
	if err == nil || err.Error() != `memors-mcp tidy: knowledge base "notes" does not exist` {
		t.Fatalf("err = %v", err)
	}
	if _, err := (&Client{}).Summary(context.Background()); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("no binary: %v", err)
	}
}

// A memors-mcp without the command, or without a flag, prints its usage:
// the failure says it is too old, in the line that names what it lacks.
func TestFailureOfAnOlderMemors(t *testing.T) {
	for script, want := range map[string]string{
		`printf 'unknown command "tidy"\n\nmemors-mcp: a knowledge base\n  MEMORS_LOG_LEVEL   debug | info\n' >&2
exit 2`: `memors-mcp tidy: unknown command "tidy"`,
		`printf 'flag provided but not defined: -json\nUsage of tidy:\n  -ns string\nfatal: flag provided but not defined: -json\n' >&2
exit 1`: `memors-mcp tidy: flag provided but not defined: -json`,
	} {
		c, _ := fakeMemors(t, script)
		_, err := c.Summary(context.Background())
		var old *TooOld
		if !errors.As(err, &old) || old.Detail != want {
			t.Errorf("err = %v, want too old with %q", err, want)
		}
	}
}

// Ingest reports each file as it is done; files that failed are in the
// summary, not an error of the run.
func TestIngestStreamsLines(t *testing.T) {
	c, rec := fakeMemors(t, `echo '{"path":"/n/a.md","uri":"memo://doc/1","source_uri":"file:///n/a.md","status":"new","revision":1,"chunks":2}'
echo 'not json'
echo '{"path":"/n/b.md","status":"error","error":"content is empty"}'
echo '{"summary":true,"written":1,"unchanged":0,"skipped":0,"derived_pages":0,"failed":1,"pending":0}'
echo 'fatal: 1 of 2 files failed' >&2
exit 1`)
	var lines []IngestLine
	sum, err := c.Ingest(context.Background(), "/n", IngestOptions{Namespace: "notes", Tags: []string{"mine"}, Exts: []string{"md", "txt"}, MaxBytes: 2048}, func(l IngestLine) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if sum.Written != 1 || sum.Failed != 1 || len(lines) != 2 || lines[0].Status != "new" || lines[1].Error == "" {
		t.Fatalf("sum = %+v, lines = %+v", sum, lines)
	}
	if got := calls(t, rec); !strings.HasSuffix(got[0], "|ingest /n --json --keep-going --ns notes --tags mine --ext md,txt --max-bytes 2048") {
		t.Errorf("call = %q", got[0])
	}
}

// Without a summary the run failed as a whole.
func TestIngestWithoutSummaryFails(t *testing.T) {
	c, _ := fakeMemors(t, `echo 'fatal: stat /n: no such file or directory' >&2
exit 1`)
	if _, err := c.Ingest(context.Background(), "/n", IngestOptions{}, nil); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v", err)
	}
}

func TestForgetArguments(t *testing.T) {
	c, rec := fakeMemors(t, `echo 'forgot memo://doc/1: the file was deleted'`)
	if err := c.Forget(context.Background(), "memo://doc/1", "the file was deleted"); err != nil {
		t.Fatal(err)
	}
	if got := calls(t, rec); !strings.HasSuffix(got[0], "|forget memo://doc/1 --reason the file was deleted") {
		t.Errorf("call = %q", got[0])
	}
	if err := c.Forget(context.Background(), "memo://doc/1", "  "); err == nil {
		t.Error("forgetting without a reason ran")
	}
}
