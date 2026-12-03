package ui

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
	_ "modernc.org/sqlite/vec"

	"github.com/kKEo/memors/internal/embedding"
	"github.com/kKEo/memors/internal/kb"
	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/internal/obs"
	"github.com/kKEo/memors/internal/retrieve"
)

func newUI(t *testing.T) (*Server, *kb.Store, *retrieve.Service) {
	t.Helper()
	ctx := context.Background()
	db, err := kb.Open(ctx, t.TempDir(), "ui", kb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store := kb.NewStore(db, embedding.NewHashEmbedder(64))
	for i, body := range []string{
		"# Client.Connect\n\n`Connect(ctx, addr)` dials the Widgets Server; the context controls the dial timeout. On ERR_CONN_RESET the Retry Policy decides.\n",
		"# Retry Policy\n\nThe Retry Policy retries idempotent calls with exponential backoff; ERR_CONN_RESET is retried.\n",
		"# Widgets Server\n\nThe Widgets Server accepts connections from Client.Connect and enforces deadlines.\n",
	} {
		if _, err := store.Ingest(ctx, kb.IngestInput{Namespace: "widgets", Content: body, Source: kb.SourceInput{URI: "https://w.example/" + strconv.Itoa(i), Title: strings.TrimPrefix(strings.SplitN(body, "\n", 2)[0], "# "), Kind: kb.KindDoc, Origin: kb.OriginWeb}, Trust: kb.TrustUser, Actor: "t", Channel: kb.ChannelCLI}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Remember(ctx, kb.RememberInput{Namespace: "widgets", Statement: "Client.Connect takes its timeout from the context.", About: []string{"Client.Connect"}, EvidenceURI: "memo://chunk/1", Origin: kb.OriginUserSaid, Trust: kb.TrustUser, Actor: "t", Channel: kb.ChannelCLI}); err != nil {
		t.Fatal(err)
	}
	ent, _ := store.ReadEntity(ctx, "Client.Connect", "widgets")
	if _, err := store.WritePage(ctx, kb.PageInput{Namespace: "widgets", Kind: kb.PageKindEntity, SubjectID: ent.ID, Title: "Client.Connect", Content: "# Client.Connect\n\nDials the server (memo://chunk/1).\n", Sources: []int64{1}, Actor: "t", Channel: kb.ChannelTool}); err != nil {
		t.Fatal(err)
	}
	svc := retrieve.New(store, retrieve.Default, false)
	s := New(store, svc, "test")
	return s, store, svc
}

func get(t *testing.T, h http.Handler, path, host string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if host != "" {
		req.Host = host
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res.StatusCode, string(body)
}

// The UI's numbers are the CLI's numbers: same service, same request shape.
func TestSearchNumbersEqualTheService(t *testing.T) {
	s, _, svc := newUI(t)
	q := "how does Client.Connect relate to the Retry Policy"
	want, err := svc.Search(context.Background(), retrieve.Request{Query: q, Mode: retrieve.ModeAuto, Granularity: retrieve.GranularityDocument, ResponseFormat: retrieve.FormatExplain, Limit: 10, MaxTokens: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Search(context.Background(), q, "", "", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Results) != len(want.Results) || len(got.Results) == 0 {
		t.Fatalf("result counts differ: %d vs %d", len(got.Results), len(want.Results))
	}
	for i := range got.Results {
		if got.Results[i].URI != want.Results[i].URI || got.Results[i].Score != want.Results[i].Score || got.Results[i].Why.Fused != want.Results[i].Why.Fused {
			t.Fatalf("result %d differs: %+v vs %+v", i, got.Results[i], want.Results[i])
		}
	}
	// And the rendered page carries those same numbers.
	_, body := get(t, s.Handler(), "/search?q="+strings.ReplaceAll(q, " ", "+"), "")
	re := regexp.MustCompile(`data-address="([^"]+)" data-final="([0-9.]+)"`)
	m := re.FindAllStringSubmatch(body, -1)
	if len(m) != len(want.Results) {
		t.Fatalf("rendered %d rows, want %d\n%s", len(m), len(want.Results), body)
	}
	for i, row := range m {
		if row[1] != want.Results[i].URI || row[2] != strconv.FormatFloat(want.Results[i].Score, 'f', 5, 64) {
			t.Fatalf("row %d: %v vs %+v", i, row, want.Results[i])
		}
	}
	if !strings.Contains(body, "entity and graph arms added") || !strings.Contains(body, "why rank 1") {
		t.Fatal("the explain panel and trace should render")
	}
}

func TestRoutesRenderAndAreReadOnly(t *testing.T) {
	s, store, _ := newUI(t)
	h := s.Handler()
	for _, path := range []string{"/", "/search", "/doc/" + firstDoc(t, store), "/chunk/1", "/facts", "/facts?as_of=2020-01-01", "/entity/Client.Connect", "/pages", "/book", "/status", "/log", "/lint", "/eval"} {
		code, body := get(t, h, path, "")
		if code != http.StatusOK {
			t.Errorf("%s: %d\n%s", path, code, body)
		}
		if !strings.Contains(body, "read-only") {
			t.Errorf("%s: layout missing", path)
		}
	}
	pages, _ := store.ListPages(context.Background(), kb.PageFilter{})
	if code, body := get(t, h, "/page/"+pages[0].ID, ""); code != 200 || !strings.Contains(body, "derived") || !strings.Contains(body, "memo://chunk/1") {
		t.Fatalf("page view: %d %s", code, body)
	}
	if code, _ := get(t, h, "/doc/nope", ""); code != http.StatusNotFound {
		t.Fatalf("missing doc: %d", code)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/search", strings.NewReader("q=x"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s should be refused, got %d", method, rec.Code)
		}
	}
	// Nothing changed.
	st, _ := store.Status(context.Background())
	if st.LiveDocuments != 3 || st.Facts != 1 {
		t.Fatalf("the UI changed the store: %+v", st)
	}
}

// The book: contents in outline order, a reading view with the pages before
// and after, badges for what is unwritten or stale, and nothing for a
// namespace without an outline.
func TestBookView(t *testing.T) {
	s, store, _ := newUI(t)
	h := s.Handler()
	ctx := context.Background()
	if code, body := get(t, h, "/book", ""); code != 200 || !strings.Contains(body, "No namespace has an outline yet") {
		t.Fatalf("book index without an outline: %d %s", code, body)
	}
	if code, _ := get(t, h, "/book/widgets", ""); code != http.StatusNotFound {
		t.Fatalf("a namespace without an outline has no book: %d", code)
	}
	connect, _ := store.ReadEntity(ctx, "Client.Connect", "widgets")
	retry, _ := store.ReadEntity(ctx, "Retry Policy", "widgets")
	pages, _ := store.ListPages(ctx, kb.PageFilter{})
	entityPage := pages[0]
	cands, _ := store.OutlineCandidates(ctx, "widgets")
	var source string
	for _, c := range cands {
		if c.Kind == kb.MemberSource && c.Title == "Widgets Server" {
			source = c.ID
		}
	}
	o, err := store.SetOutline(ctx, "widgets", []kb.OutlineChapter{
		{Title: "Connecting", Members: []kb.OutlineMember{{Kind: kb.MemberEntity, ID: connect.ID}, {Kind: kb.MemberSource, ID: source}}},
		{Title: "Retrying", Members: []kb.OutlineMember{{Kind: kb.MemberEntity, ID: retry.ID}}},
	}, "t", kb.ChannelCLI)
	if err != nil {
		t.Fatal(err)
	}
	chapter, err := store.WritePage(ctx, kb.PageInput{Namespace: "widgets", Kind: kb.PageKindTopic, SubjectID: o.Chapters[0].ID, Title: "Connecting",
		Content: "# Connecting\n\nStart with Client.Connect.<script>alert(1)</script>\n", Deps: []string{entityPage.ID}, Actor: "t"})
	if err != nil {
		t.Fatal(err)
	}
	overview, err := store.WritePage(ctx, kb.PageInput{Namespace: "widgets", Kind: kb.PageKindOverview, SubjectID: kb.OverviewSubject, Title: "Overview", Content: "# Overview\n\nOne chapter: Connecting.\n", Deps: []string{chapter.ID}, Actor: "t"})
	if err != nil {
		t.Fatal(err)
	}

	// One outlined namespace: the index goes straight to it.
	req := httptest.NewRequest(http.MethodGet, "/book", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/book/widgets" {
		t.Fatalf("book index: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	code, body := get(t, h, "/book/widgets", "")
	if code != 200 {
		t.Fatalf("contents: %d %s", code, body)
	}
	at := 0
	for _, want := range []string{`/book/widgets/` + overview.ID + `">Overview`, `/book/widgets/` + chapter.ID + `">Connecting`, `/book/widgets/` + entityPage.ID + `">Client.Connect`,
		`">Widgets Server</a> <span class="badge">source</span>`, `Retrying <span class="badge">not written yet</span>`} {
		i := strings.Index(body[at:], want)
		if i < 0 {
			t.Fatalf("contents lack %q after %d:\n%s", want, at, body)
		}
		at += i
	}

	// Reading: the first page has no previous, the last no next.
	code, body = get(t, h, "/book/widgets/"+overview.ID, "")
	if code != 200 || strings.Contains(body, "‹") || !strings.Contains(body, "Connecting ›") || !strings.Contains(body, `class="here">Overview`) {
		t.Fatalf("first page: %d %s", code, body)
	}
	code, body = get(t, h, "/book/widgets/"+chapter.ID, "")
	if code != 200 || !strings.Contains(body, "‹ Overview") || !strings.Contains(body, "Client.Connect ›") || strings.Contains(body, "<script>alert") ||
		!strings.Contains(body, `<a href="/page/`+entityPage.ID+`">memo://page/`+entityPage.ID+`</a> <span class="muted">page</span>`) {
		t.Fatalf("chapter page: %d %s", code, body)
	}
	code, body = get(t, h, "/book/widgets/"+entityPage.ID, "")
	if code != 200 || !strings.Contains(body, "‹ Connecting") || strings.Contains(body, "›") {
		t.Fatalf("last page: %d %s", code, body)
	}
	if code, _ := get(t, h, "/book/widgets/nope", ""); code != http.StatusNotFound {
		t.Fatalf("unknown page: %d", code)
	}
	// The plain page view links a chapter to the book, not to an entity.
	if _, body = get(t, h, "/page/"+chapter.ID, ""); !strings.Contains(body, `/book/widgets/`+chapter.ID+`">in the book`) || strings.Contains(body, `href="/entity/`) {
		t.Fatalf("chapter in the page view: %s", body)
	}
	// Rewriting the chapter's only member page sends the chapter back.
	if _, err := store.WritePage(ctx, kb.PageInput{Namespace: "widgets", Kind: kb.PageKindEntity, SubjectID: connect.ID, Title: "Client.Connect", Content: "# Client.Connect\n\nDials (memo://chunk/1). Revised.\n", Sources: []int64{1}, Actor: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, body = get(t, h, "/book/widgets", ""); !strings.Contains(body, `">Connecting</a> <span class="badge stale">stale</span>`) {
		t.Fatalf("stale chapter badge:\n%s", body)
	}
}

func TestHostGuardAndLoopback(t *testing.T) {
	s, _, _ := newUI(t)
	ln, err := s.Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	h := s.Handler()
	if code, _ := get(t, h, "/", ln.Addr().String()); code != http.StatusOK {
		t.Fatalf("bound address should be allowed: %d", code)
	}
	if code, _ := get(t, h, "/", "evil.example:80"); code != http.StatusForbidden {
		t.Fatalf("foreign Host header should be refused: %d", code)
	}
	if _, err := New(nil, nil, "t").Listen("0.0.0.0:0", false); err == nil {
		t.Fatal("non-loopback bind must be refused without --allow-remote")
	}
}

func firstDoc(t *testing.T, store *kb.Store) string {
	list, err := store.List(context.Background(), kb.ListOptions{})
	if err != nil || len(list) == 0 {
		t.Fatal("no documents")
	}
	return list[0].DocumentID
}

func TestMetricsRoute(t *testing.T) {
	s, _, _ := newUI(t)
	h := s.Handler()
	if code, _ := get(t, h, "/", ""); code != 200 {
		t.Fatal(code)
	}
	code, body := get(t, h, "/metrics", "")
	if code != 200 || !strings.Contains(body, "# TYPE memors_ui_requests_total counter") || !strings.Contains(body, `memors_ui_requests_total{route="GET /{$}",status="200"}`) {
		t.Fatalf("metrics: %d\n%s", code, body)
	}
	req := httptest.NewRequest(http.MethodPost, "/metrics", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics: %d", rec.Code)
	}
}

func TestIngestConsole(t *testing.T) {
	s, store, _ := newUI(t)
	h := s.Handler()
	ctx := context.Background()

	code, body := get(t, h, "/ingest", "")
	if code != 200 || !strings.Contains(body, "No ingests recorded") || strings.Contains(body, `http-equiv="refresh"`) {
		t.Fatalf("empty console: %d\n%s", code, body)
	}

	id, err := store.StartIngestRun(ctx, kb.IngestRunInput{Channel: kb.ChannelCLI, Actor: "cli", Namespace: "widgets", Total: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordIngestItem(ctx, id, kb.IngestItem{Name: "a.md", URI: "memo://doc/x", Outcome: kb.OutcomeNew, Revision: 1, Chunks: 3, Embedded: 3, Bytes: 2048, Ms: 12}); err != nil {
		t.Fatal(err)
	}
	code, body = get(t, h, "/ingest", "")
	if code != 200 || !strings.Contains(body, `http-equiv="refresh"`) || !strings.Contains(body, `<span class="badge running">running</span>`) || !strings.Contains(body, "1/2") || !strings.Contains(body, "2.0 KB") {
		t.Fatalf("running console: %d\n%s", code, body)
	}
	if _, body = get(t, h, "/ingest?refresh=off", ""); strings.Contains(body, `http-equiv="refresh"`) {
		t.Error("refresh=off still refreshes")
	}
	code, body = get(t, h, "/ingest/"+id, "")
	if code != 200 || !strings.Contains(body, "a.md") || !strings.Contains(body, "memo://doc/x") || !strings.Contains(body, `http-equiv="refresh"`) {
		t.Fatalf("run page: %d\n%s", code, body)
	}

	if err := store.FinishIngestRun(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	code, body = get(t, h, "/ingest", "")
	if code != 200 || strings.Contains(body, `http-equiv="refresh"`) || !strings.Contains(body, `<span class="badge done">done</span>`) {
		t.Fatalf("finished console: %d\n%s", code, body)
	}
	if code, body = get(t, h, "/status", ""); code != 200 || !strings.Contains(body, "Recent ingests") {
		t.Errorf("status lacks recent ingests: %d", code)
	}
	if code, _ = get(t, h, "/ingest/missing", ""); code != 404 {
		t.Errorf("unknown run: %d, want 404", code)
	}
}

type fakeLive struct{ snap live.Snapshot }

func (f fakeLive) Live() live.Snapshot { return f.snap }

func TestLivePage(t *testing.T) {
	_, store, svc := newUI(t)
	now := time.Now()
	reg := obs.NewRegistry()
	reg.Counter("memors_mcp_tool_calls_total", "", "tool", "outcome").With("search", "ok").Add(3)
	reg.Counter("memors_mcp_tool_calls_total", "", "tool", "outcome").With("search", "tool_error").Inc()
	reg.Histogram("memors_mcp_tool_call_duration_seconds", "", obs.LatencyBuckets, "tool").With("search").Observe(0.004)
	reg.Counter("memors_store_ingests_total", "", "outcome").With("new").Add(2)
	src := fakeLive{live.Snapshot{Version: "v1", KBPath: "/kb/x.db", Model: "hash", Started: now.Add(-time.Hour), Background: "idle",
		Sessions: []live.Session{
			{ID: "abcdef123456789", Key: "c0ffee000001", Client: "claude-code", ClientVersion: "2.1.4", Since: now.Add(-time.Minute), Calls: 4, LastCall: now, LastSeen: now, Open: true, Stream: true},
			{ID: "fedcba987654321", Key: "c0ffee000002", Client: "cursor", Since: now.Add(-time.Hour), LastSeen: now.Add(-5 * time.Minute)},
		},
		InFlight: []live.Call{{Tool: "ingest", Client: "claude-code", Started: now.Add(-2 * time.Second), Namespace: "web", RunID: "run-42"}}}}
	h := New(store, svc, "test", WithLive(src), WithRegistry(reg)).Handler()

	// The overview: plain words, no session handles, no paths.
	code, body := get(t, h, "/live", "")
	if code != 200 {
		t.Fatalf("/live: %d\n%s", code, body)
	}
	for _, want := range []string{"Running for 1 hour. 1 agent is connected and 1 task is in progress.",
		`<span class="name">Claude Code</span> <span class="muted">2.1.4</span>`, `<span class="badge done">connected</span>`, `<span class="badge left">left</span>`,
		"1 more left recently", "4 calls", "active just now", "no calls yet",
		`<span class="name">Claude Code</span> is adding documents to <b>web</b>`, `href="/ingest/run-42"`,
		`<dd>3</dd><dt>documents</dt>`, `<dd>1</dd><dt>fact</dt>`,
		`<span class="name">search</span></td><td class="muted wide">looked something up</td><td class="num">4</td><td><meter min="0" max="4" value="4"></meter>`, `<span class="warn">1 failed</span>`,
		"1 request from agents failed.", `http-equiv="refresh" content="5"`, `href="/live?refresh=off">Pause updates</a>`, `href="/live?details=1">Show technical details</a>`,
		`href="/live">Live</a>`, "up 1h0m0s"} {
		if !strings.Contains(body, want) {
			t.Errorf("/live lacks %q", want)
		}
	}
	for _, hidden := range []string{"c0ffee000001", "/kb/x.db", "p95", "abcdef12", "fedcba98", "style="} {
		if strings.Contains(body, hidden) {
			t.Errorf("/live overview shows %q", hidden)
		}
	}

	// The technical tables, one link away, keep everything the page had.
	code, body = get(t, h, "/live?details=1&refresh=off", "")
	if code != 200 {
		t.Fatalf("/live?details=1: %d\n%s", code, body)
	}
	for _, want := range []string{"claude-code", `<span class="muted">2.1.4</span>`, `<span class="badge stale">left</span>`, "c0ffee000001", "1 connected now",
		"/kb/x.db", `<td>search</td><td class="num">4</td>`, `<span class="warn">1</span>`,
		`href="/live?details=1">Resume updates</a>`, `href="/live?refresh=off">Hide technical details</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("/live?details=1 lacks %q", want)
		}
	}
	if strings.Contains(body, `http-equiv="refresh"`) {
		t.Error("/live?refresh=off still reloads")
	}
	for _, raw := range []string{"abcdef12", "fedcba98"} {
		if strings.Contains(body, raw) {
			t.Errorf("/live shows the raw session id %q", raw)
		}
	}
	if _, body = get(t, h, "/ingest", ""); !strings.Contains(body, "In flight on this server") || !strings.Contains(body, `http-equiv="refresh" content="2"`) {
		t.Error("/ingest lacks the in-flight banner")
	}

	plain := New(store, svc, "test").Handler()
	if code, _ = get(t, plain, "/live", ""); code != 404 {
		t.Errorf("standalone /live: %d, want 404", code)
	}
	if _, body = get(t, plain, "/status", ""); !strings.Contains(body, "serve --http") || strings.Contains(body, `href="/live"`) {
		t.Error("standalone status should point at serve --http and hide Live")
	}
}

func TestQuantile(t *testing.T) {
	b := []obs.Bucket{{Le: 0.01, Count: 50}, {Le: 0.1, Count: 90}, {Le: 1, Count: 100}, {Le: math.Inf(1), Count: 100}}
	for q, want := range map[float64]float64{0.5: 0.01, 0.25: 0.005, 0.7: 0.055, 0.95: 0.55} {
		if got := quantile(b, q); math.Abs(got-want) > 1e-9 {
			t.Errorf("q%.2f = %v, want %v", q, got, want)
		}
	}
	if !math.IsNaN(quantile([]obs.Bucket{{Le: math.Inf(1)}}, 0.5)) {
		t.Error("empty histogram should be NaN")
	}
	if got := quantile([]obs.Bucket{{Le: 1, Count: 1}, {Le: math.Inf(1), Count: 10}}, 0.9); got != 1 {
		t.Errorf("rank in +Inf = %v, want last finite bound", got)
	}
}

func TestPageRendersMarkdownSafely(t *testing.T) {
	s, store, _ := newUI(t)
	ctx := context.Background()
	ent, _ := store.ReadEntity(ctx, "Retry Policy", "widgets")
	content := "# Retry Policy\n\n<script>alert(1)</script>\n\nRetries on ERR_CONN_RESET (memo://chunk/2). See also memo://chunk/2 and `memo://chunk/3`.\n\n| Case | Retried |\n|---|---|\n| reset | yes |\n\n```\nmemo://chunk/1\n```\n"
	if _, err := store.WritePage(ctx, kb.PageInput{Namespace: "widgets", Kind: kb.PageKindEntity, SubjectID: ent.ID, Title: "Retry Policy", Content: content, Sources: []int64{2}, Actor: "t", Channel: kb.ChannelTool}); err != nil {
		t.Fatal(err)
	}
	var id string
	pages, _ := store.ListPages(ctx, kb.PageFilter{})
	for _, p := range pages {
		if p.Title == "Retry Policy" {
			id = p.ID
		}
	}
	code, body := get(t, s.Handler(), "/page/"+id, "")
	if code != 200 {
		t.Fatalf("page: %d %s", code, body)
	}
	for _, want := range []string{"raw HTML omitted", "<table>", `<a href="/chunk/2">memo://chunk/2</a>`, "<code>memo://chunk/3</code>", "<pre><code>memo://chunk/1\n</code></pre>"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "alert(1)") || strings.Contains(body, `href="/chunk/3"`) || strings.Contains(body, `href="/chunk/1"`) {
		t.Fatalf("unsafe or over-linked render:\n%s", body)
	}
	mdPart := body[strings.Index(body, `<div class="md">`):strings.Index(body, "<h2>Built from</h2>")]
	if strings.Count(mdPart, `href="/chunk/2"`) != 2 {
		t.Fatalf("both plain citations should link:\n%s", mdPart)
	}
	// A revised source marks the page stale; the banner still sits above the content.
	if _, err := store.Ingest(ctx, kb.IngestInput{Namespace: "widgets", Content: "# Retry Policy\n\nThe Retry Policy now gives up after three attempts.\n", Source: kb.SourceInput{URI: "https://w.example/1", Title: "Retry Policy", Kind: kb.KindDoc, Origin: kb.OriginWeb}, Trust: kb.TrustUser, Actor: "t", Channel: kb.ChannelCLI}); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, s.Handler(), "/page/"+id, "")
	bannerAt, contentAt := strings.Index(body, "Stale:"), strings.Index(body, `<div class="md">`)
	if bannerAt < 0 || contentAt < 0 || bannerAt > contentAt {
		t.Fatalf("stale banner missing or below the content:\n%s", body)
	}
}

func TestLinkMemoURIs(t *testing.T) {
	cases := map[string]string{
		"see memo://chunk/1.":                      "see [memo://chunk/1](/chunk/1).",
		"[memo://chunk/1](/chunk/1)":               "[memo://chunk/1](/chunk/1)",
		"[x](memo://chunk/1)":                      "[x](memo://chunk/1)",
		"`memo://chunk/1` and memo://fact/abc-1":   "`memo://chunk/1` and [memo://fact/abc-1](/fact/abc-1)",
		"memo://unknown/1":                         "memo://unknown/1",
		"```\nmemo://chunk/1\n```\nmemo://chunk/1": "```\nmemo://chunk/1\n```\n[memo://chunk/1](/chunk/1)",
		"    memo://chunk/1":                       "    memo://chunk/1",
	}
	for in, want := range cases {
		if got := linkMemoURIs(in); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestLiveWords(t *testing.T) {
	for in, want := range map[string]string{"claude-code": "Claude Code", "Codex": "Codex", "my-agent": "my-agent", " ": "Unnamed agent"} {
		if got := clientName(in); got != want {
			t.Errorf("clientName(%q) = %q, want %q", in, got, want)
		}
	}
	for d, want := range map[time.Duration]string{20 * time.Second: "just now", 3 * time.Minute: "3 min ago", 2 * time.Hour: "2 h ago", 30 * time.Hour: "yesterday", 96 * time.Hour: "4 days ago"} {
		if got := ago(d); got != want {
			t.Errorf("ago(%v) = %q, want %q", d, got, want)
		}
	}
	for d, want := range map[time.Duration]string{time.Second: "1 second", 12 * time.Second: "12 seconds", 90 * time.Second: "1 minute", 3 * time.Hour: "3 hours", 72 * time.Hour: "3 days"} {
		if got := spell(d); got != want {
			t.Errorf("spell(%v) = %q, want %q", d, got, want)
		}
	}
	for ms, want := range map[float64]string{0.4: "under 1 ms", 12.4: "12 ms", 1400: "1.4 s"} {
		if got := took(ms); got != want {
			t.Errorf("took(%v) = %q, want %q", ms, got, want)
		}
	}
	if got := took(math.NaN()); got != "—" {
		t.Errorf("took(NaN) = %q", got)
	}
	for n, want := range map[int]string{7: "7", 5210: "5,210", 1234567: "1,234,567"} {
		if got := comma(n); got != want {
			t.Errorf("comma(%d) = %q, want %q", n, got, want)
		}
	}
	if toolDid("search") == "" || toolDid("nope") != "" || toolDoing("nope") != "is running nope" {
		t.Error("tool words: a known tool has a description, an unknown one falls back to its name")
	}
	if got := liveHeadline(5*time.Minute, 0, 2); got != "Running for 5 minutes. No agents are connected and 2 tasks are in progress." {
		t.Errorf("liveHeadline = %q", got)
	}
}

// The UI's policy is style-src 'self': an inline style attribute would be
// dropped by the browser, and the pages follow the system appearance.
func TestStylesheet(t *testing.T) {
	if !strings.Contains(styleCSS, "prefers-color-scheme:dark") || !strings.Contains(styleCSS, "color-scheme:light dark") {
		t.Error("the stylesheet has no dark appearance")
	}
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, _ := templateFS.ReadFile("templates/" + e.Name())
		if strings.Contains(string(b), "style=") {
			t.Errorf("%s uses an inline style, which the content security policy blocks", e.Name())
		}
	}
}
