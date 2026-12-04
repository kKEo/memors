package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kKEo/memors/internal/kb"
)

// cliHarness runs commands against a knowledge base in a temporary home.
type cliHarness struct {
	t    *testing.T
	home string
}

func newCLIHarness(t *testing.T) *cliHarness {
	t.Helper()
	home := t.TempDir()
	t.Setenv("MEMORS_HOME", home)
	t.Setenv("MEMORS_KB", "demo")
	return &cliHarness{t: t, home: home}
}

func (h *cliHarness) run(args ...string) (string, string, int) {
	var out, errOut bytes.Buffer
	code := Main(context.Background(), "dev", args, &out, &errOut)
	return out.String(), errOut.String(), code
}

// ok runs a command that must succeed and returns its output.
func (h *cliHarness) ok(args ...string) string {
	h.t.Helper()
	out, errOut, code := h.run(args...)
	if code != 0 {
		h.t.Fatalf("%v: exit %d\n%s%s", args, code, out, errOut)
	}
	return out
}

func (h *cliHarness) store() (*kb.Store, func()) {
	h.t.Helper()
	db, err := kb.Open(context.Background(), filepath.Join(h.home, "kb"), "demo", kb.Options{})
	if err != nil {
		h.t.Fatal(err)
	}
	return kb.NewStore(db, nil), func() { db.Close() }
}

func (h *cliHarness) sources(ns string) int {
	h.t.Helper()
	s, done := h.store()
	defer done()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM sources WHERE namespace = ?`, ns).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// jsonLines decodes `ingest --json` output: a line per file, then the summary.
func jsonLines(t *testing.T, out string) ([]ingestLine, ingestSummary) {
	t.Helper()
	var lines []ingestLine
	var sum ingestSummary
	for _, raw := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(raw, `"summary":true`) {
			if err := json.Unmarshal([]byte(raw), &sum); err != nil {
				t.Fatalf("summary %q: %v", raw, err)
			}
			continue
		}
		var l ingestLine
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("line %q: %v", raw, err)
		}
		lines = append(lines, l)
	}
	return lines, sum
}

// A file is known by its path, so a folder ingested twice is stored once,
// and a changed file becomes a new revision of the same source.
func TestIngestFolderTwiceIsUnchanged(t *testing.T) {
	h := newCLIHarness(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.md"), "# A\n\nalpha beta\n")
	write(t, filepath.Join(dir, "sub", "b.md"), "# B\n\ngamma delta\n")
	write(t, filepath.Join(dir, ".obsidian", "c.md"), "# Hidden\n\nnot a note\n")

	lines, sum := jsonLines(t, h.ok("ingest", dir, "--ns", "notes", "--embed=false", "--json"))
	if sum.Written != 2 || sum.Unchanged != 0 || len(lines) != 2 {
		t.Fatalf("first run: %+v %+v", sum, lines)
	}
	for _, l := range lines {
		if l.Status != "new" || !strings.HasPrefix(l.SourceURI, "file:///") || !strings.HasPrefix(l.URI, "memo://doc/") {
			t.Errorf("line = %+v", l)
		}
	}

	_, sum = jsonLines(t, h.ok("ingest", dir, "--ns", "notes", "--embed=false", "--json"))
	if sum.Written != 0 || sum.Unchanged != 2 {
		t.Fatalf("second run: %+v", sum)
	}
	if n := h.sources("notes"); n != 2 {
		t.Fatalf("sources after two runs = %d, want 2", n)
	}

	write(t, filepath.Join(dir, "a.md"), "# A\n\nalpha beta, revised\n")
	lines, sum = jsonLines(t, h.ok("ingest", dir, "--ns", "notes", "--embed=false", "--json"))
	if sum.Written != 1 || sum.Unchanged != 1 {
		t.Fatalf("third run: %+v", sum)
	}
	for _, l := range lines {
		if strings.HasSuffix(l.Path, "a.md") && (l.Status != "revised" || l.Revision != 2) {
			t.Errorf("revised line = %+v", l)
		}
	}
	if n := h.sources("notes"); n != 2 {
		t.Fatalf("sources after a revision = %d, want 2", n)
	}
}

// A file stored before sources carried their path has no URI; the next
// ingest of the same content names that source instead of adding one.
func TestIngestAdoptsUnnamedSource(t *testing.T) {
	h := newCLIHarness(t)
	body := "# Old\n\nstored before paths were kept\n"
	s, done := h.store()
	if _, err := s.Ingest(context.Background(), kb.IngestInput{Namespace: "notes", Content: body, Trust: kb.TrustUser, Actor: "cli", Channel: kb.ChannelCLI,
		Source: kb.SourceInput{Title: "Old", Kind: kb.KindDoc, Origin: kb.OriginUserSaid}}); err != nil {
		t.Fatal(err)
	}
	done()

	file := filepath.Join(t.TempDir(), "old.md")
	write(t, file, body)
	lines, sum := jsonLines(t, h.ok("ingest", file, "--ns", "notes", "--embed=false", "--json"))
	if sum.Unchanged != 1 || sum.Written != 0 || lines[0].Status != "unchanged" {
		t.Fatalf("adopt: %+v %+v", sum, lines)
	}
	if n := h.sources("notes"); n != 1 {
		t.Fatalf("sources = %d, want 1", n)
	}
	s, done = h.store()
	defer done()
	var uri string
	if err := s.DB().QueryRow(`SELECT uri FROM sources WHERE namespace = 'notes'`).Scan(&uri); err != nil || !strings.HasSuffix(uri, "/old.md") {
		t.Fatalf("uri = %q, %v", uri, err)
	}
}

// --keep-going reports a bad file and carries on; --ext widens what a folder
// gives; --max-bytes and empty files are skipped, not failures.
func TestIngestKeepGoingExtAndTags(t *testing.T) {
	h := newCLIHarness(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.md"), "# A\n\nalpha\n")
	write(t, filepath.Join(dir, "b.txt"), "plain text note\n")
	write(t, filepath.Join(dir, "empty.md"), "   \n")
	write(t, filepath.Join(dir, "big.md"), "# Big\n\n"+strings.Repeat("word ", 400))

	if _, errOut, code := h.run("ingest", dir, "--ns", "n", "--embed=false"); code != 1 || !strings.Contains(errOut, "content is empty") {
		t.Fatalf("without --keep-going an empty file stops the run: %d %s", code, errOut)
	}
	lines, sum := jsonLines(t, h.ok("ingest", dir, "--ns", "n", "--embed=false", "--ext", "md,.TXT", "--keep-going", "--max-bytes", "1000", "--tags", "mine,notes", "--json"))
	if sum.Written+sum.Unchanged != 2 || sum.Skipped != 2 || sum.Failed != 0 {
		t.Fatalf("summary = %+v, lines = %+v", sum, lines)
	}
	reasons := map[string]string{}
	for _, l := range lines {
		reasons[filepath.Base(l.Path)] = l.Status + ":" + l.Reason
	}
	if reasons["empty.md"] != "skipped:empty" || !strings.HasPrefix(reasons["big.md"], "skipped:larger than") {
		t.Errorf("reasons = %v", reasons)
	}
	s, done := h.store()
	defer done()
	var tags string
	if err := s.DB().QueryRow(`SELECT tags_json FROM sources WHERE title = 'b.txt'`).Scan(&tags); err != nil || tags != `["mine","notes"]` {
		t.Fatalf("tags = %q, %v", tags, err)
	}
}

// A tool call may not revise a document a person vouched for: the revision
// would keep the trust the person gave it.
func TestToolIngestCannotReviseUserSource(t *testing.T) {
	h := newCLIHarness(t)
	file := filepath.Join(t.TempDir(), "mine.md")
	write(t, file, "# Mine\n\nwhat I wrote\n")
	lines, _ := jsonLines(t, h.ok("ingest", file, "--ns", "notes", "--embed=false", "--json"))

	s, done := h.store()
	defer done()
	ctx := context.Background()
	in := kb.IngestInput{Namespace: "notes", Content: "# Mine\n\nwhat an agent wrote\n", Trust: kb.TrustAgent, Actor: "agent", Channel: kb.ChannelTool,
		Source: kb.SourceInput{URI: lines[0].SourceURI, Title: "Mine", Kind: kb.KindDoc, Origin: kb.OriginAgentDerived}}
	var needs *kb.ErrNeedsHuman
	if _, err := s.Ingest(ctx, in); !asErr(err, &needs) || needs.Trust != kb.TrustUser {
		t.Fatalf("by uri: %v", err)
	}
	_, id, _ := kb.ParseURI(lines[0].URI)
	in.Source.URI, in.DocumentID = "", id
	if _, err := s.Ingest(ctx, in); !asErr(err, &needs) {
		t.Fatalf("by document: %v", err)
	}
	// The same content is no revision, so it is still answered as unchanged.
	in.Content = "# Mine\n\nwhat I wrote\n"
	if res, err := s.Ingest(ctx, in); err != nil || !res.Dedup {
		t.Fatalf("unchanged content: %+v %v", res, err)
	}
	// An agent's own document stays the agent's to revise.
	own := kb.IngestInput{Namespace: "notes", Content: "first", Trust: kb.TrustAgent, Actor: "agent", Channel: kb.ChannelTool,
		Source: kb.SourceInput{URI: "https://example.test/a", Title: "A", Kind: kb.KindDoc, Origin: kb.OriginWeb}}
	if _, err := s.Ingest(ctx, own); err != nil {
		t.Fatal(err)
	}
	own.Content = "second"
	if res, err := s.Ingest(ctx, own); err != nil || res.Revision != 2 {
		t.Fatalf("agent revising its own: %+v %v", res, err)
	}
}

func asErr(err error, target **kb.ErrNeedsHuman) bool {
	e, ok := err.(*kb.ErrNeedsHuman)
	if ok {
		*target = e
	}
	return ok
}

// facts ls filters by trust and pages; trust promote takes several
// addresses, leaves alone what --if-trust excludes and reports each.
func TestFactsFilterAndPromoteSeveral(t *testing.T) {
	h := newCLIHarness(t)
	file := filepath.Join(t.TempDir(), "i.md")
	write(t, file, "# Interceptors\n\nInterceptors run in registration order.\n")
	h.ok("ingest", file, "--ns", "grpc", "--embed=false")

	s, done := h.store()
	var uris []string
	for _, st := range []string{"Fact one about interceptors.", "Fact two about retries.", "Fact three about deadlines."} {
		f, err := s.Remember(context.Background(), kb.RememberInput{Namespace: "grpc", Statement: st, EvidenceURI: "memo://chunk/1", Origin: kb.OriginAgentDerived, Trust: kb.TrustAgent, Actor: "agent", Channel: kb.ChannelTool})
		if err != nil {
			t.Fatal(err)
		}
		uris = append(uris, f.URI)
	}
	done()
	h.ok("remember", "A fact the user said.", "--ns", "grpc", "--no-model")

	var facts []factOut
	if err := json.Unmarshal([]byte(h.ok("facts", "ls", "--ns", "grpc", "--trust", "agent", "--evidence", "--json")), &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 3 {
		t.Fatalf("agent facts = %d, want 3", len(facts))
	}
	if ev := facts[0].Evidence; ev == nil || !strings.Contains(ev.Text, "registration order") || ev.Title != "Interceptors" {
		t.Errorf("evidence = %+v", facts[0].Evidence)
	}
	var page []factOut
	if err := json.Unmarshal([]byte(h.ok("facts", "ls", "--trust", "agent", "--limit", "2", "--offset", "2", "--json", "--evidence")), &page); err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 {
		t.Fatalf("second page = %d facts, want 1", len(page))
	}
	if _, errOut, code := h.run("facts", "ls", "--trust", "expert"); code != 1 || !strings.Contains(errOut, "--trust must be") {
		t.Fatalf("bad trust: %d %s", code, errOut)
	}

	// The first is promoted by hand to curated, so --if-trust agent leaves it.
	h.ok("trust", "promote", uris[0], "--to", "curated")
	out, _, code := h.run("trust", "promote", uris[0], uris[1], "memo://fact/missing", uris[2], "--to", "user", "--if-trust", "agent", "--json")
	if code != 1 {
		t.Fatalf("a missing address fails the command at the end, got exit %d", code)
	}
	var res []trustResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(res) != 4 || res[0].Applied || res[0].Skipped == "" || !res[1].Applied || res[2].Error == "" || !res[3].Applied {
		t.Fatalf("results = %+v", res)
	}
	s, done = h.store()
	defer done()
	for i, want := range []string{kb.TrustCurated, kb.TrustUser, kb.TrustUser} {
		if got, err := s.TrustOf(context.Background(), uris[i]); err != nil || got != want {
			t.Errorf("fact %d trust = %q, %v; want %q", i, got, err, want)
		}
	}
}

// compact --no-scan lists what is open and writes nothing; --kinds filters
// the listing; submit --json prints the report; tidy counts what is left.
func TestCompactNoScanSubmitJSONAndTidy(t *testing.T) {
	h := newCLIHarness(t)
	file := filepath.Join(t.TempDir(), "i.md")
	write(t, file, "# Interceptors\n\nInterceptors run in registration order.\n")
	h.ok("ingest", file, "--ns", "grpc", "--embed=false")
	h.ok("remember", "The default deadline is 5 seconds.", "--ns", "grpc", "--about", "deadline", "--evidence", "memo://chunk/1", "--no-model")
	h.ok("remember", "The default deadline is 30 seconds.", "--ns", "grpc", "--about", "deadline", "--no-model")

	type listing struct {
		Items    []kb.WorkItem         `json:"items"`
		Evidence map[string]passageOut `json:"evidence"`
	}
	var before listing
	if err := json.Unmarshal([]byte(h.ok("compact", "--no-scan", "--json")), &before); err != nil {
		t.Fatal(err)
	}
	if len(before.Items) != 0 {
		t.Fatalf("--no-scan must not create items, got %d", len(before.Items))
	}

	var scanned listing
	if err := json.Unmarshal([]byte(h.ok("compact", "--ns", "grpc", "--json")), &scanned); err != nil {
		t.Fatal(err)
	}
	var conflict string
	for _, w := range scanned.Items {
		if w.Kind == "conflict" {
			conflict = w.ID
		}
	}
	if conflict == "" {
		t.Fatalf("no conflict item was proposed for two disagreeing facts: %+v", scanned.Items)
	}

	var only listing
	if err := json.Unmarshal([]byte(h.ok("compact", "--no-scan", "--kinds", "conflict", "--evidence", "--json")), &only); err != nil {
		t.Fatal(err)
	}
	if len(only.Items) != 1 || only.Items[0].ID != conflict {
		t.Fatalf("--kinds conflict lists %+v", only.Items)
	}
	if ev, ok := only.Evidence["memo://chunk/1"]; !ok || !strings.Contains(ev.Text, "registration order") {
		t.Errorf("evidence = %+v", only.Evidence)
	}
	if out := h.ok("compact", "--no-scan", "--kinds", "merge", "--json"); strings.Contains(out, conflict) {
		t.Errorf("--kinds merge still lists the conflict: %s", out)
	}

	var tidy struct {
		Namespaces []tidyNamespace `json:"namespaces"`
	}
	if err := json.Unmarshal([]byte(h.ok("tidy", "--json")), &tidy); err != nil {
		t.Fatal(err)
	}
	if len(tidy.Namespaces) != 1 || tidy.Namespaces[0].Open["conflict"] != 1 || tidy.Namespaces[0].Facts[kb.TrustUser] != 2 || tidy.Namespaces[0].Findings["contradiction"] == 0 {
		t.Fatalf("tidy = %+v", tidy.Namespaces)
	}
	if out := h.ok("tidy"); !strings.Contains(out, "1 conflict") {
		t.Errorf("tidy text = %s", out)
	}

	var rep struct {
		ItemID  string `json:"item_id"`
		Kind    string `json:"kind"`
		Applied bool   `json:"applied"`
	}
	if err := json.Unmarshal([]byte(h.ok("submit", conflict, "--skip", "--reason", "both are quoted from the docs", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.ItemID != conflict || rep.Kind != "conflict" {
		t.Fatalf("report = %+v", rep)
	}
	if out := h.ok("compact", "--no-scan", "--json"); strings.Contains(out, conflict) {
		t.Errorf("the skipped item is still open: %s", out)
	}
}
