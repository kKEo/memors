package kb

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kKEo/memors/internal/embedding"
)

// bundleFixture is outlineFixture plus everything else a namespace holds: a
// second revision, a superseded fact with evidence, a relation, an outline
// and a page citing a chunk and an entity. It returns the store, its file
// and the page's id.
func bundleFixture(t *testing.T) (*Store, *sql.DB, map[string]string) {
	t.Helper()
	s, db, ids := outlineFixture(t)
	ctx := context.Background()
	rev, err := s.Ingest(ctx, IngestInput{Namespace: "widgets", Content: "# Client.Connect\n\n`Connect(ctx, addr)` dials the Widgets Server, retrying twice.\n",
		Source: SourceInput{URI: "https://w.example/connect", Title: "Client.Connect", Kind: KindDoc, Origin: OriginWeb},
		Trust:  TrustUser, Actor: "t", Channel: ChannelCLI,
		Entities: []EntityInput{{Name: "Client.Connect"}, {Name: "Widgets Server"}}, Relations: []RelationInput{{From: "Client.Connect", To: "Widgets Server", Rel: "dials"}}})
	if err != nil || rev.Revision != 2 {
		t.Fatalf("revision: %+v %v", rev, err)
	}
	var chunk int64
	if err := db.QueryRow(`SELECT id FROM chunks WHERE document_id = ? ORDER BY ord LIMIT 1`, rev.DocumentID).Scan(&chunk); err != nil {
		t.Fatal(err)
	}
	old, err := s.Remember(ctx, RememberInput{Namespace: "widgets", Statement: "Connect retries once.", Origin: OriginUserSaid, Trust: TrustUser, Actor: "t", Channel: ChannelCLI})
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Remember(ctx, RememberInput{Namespace: "widgets", Statement: "Connect retries twice.", Supersedes: old.URI,
		EvidenceURI: fmt.Sprintf("memo://chunk/%d", chunk), Origin: OriginUserSaid, Trust: TrustUser, Actor: "t", Channel: ChannelCLI})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetOutline(ctx, "widgets", []OutlineChapter{{Title: "Connecting", Members: []OutlineMember{
		{Kind: MemberEntity, ID: ids["Client.Connect"]}, {Kind: MemberSource, ID: ids["source:Client.Connect"]}}}}, "t", ChannelCLI); err != nil {
		t.Fatal(err)
	}
	p, err := s.WritePage(ctx, PageInput{Namespace: "widgets", Kind: PageKindEntity, SubjectID: ids["Client.Connect"], Title: "Client.Connect",
		Content: fmt.Sprintf("Connect dials the server (memo://chunk/%d), see memo://entity/%s.\n", chunk, ids["Client.Connect"]),
		Sources: []int64{chunk}, Actor: "t", Channel: ChannelCLI})
	if err != nil {
		t.Fatal(err)
	}
	ids["page"], ids["fact"], ids["doc"] = p.ID, f.ID, rev.DocumentID
	return s, db, ids
}

func exportBundle(t *testing.T, s *Store, ns string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := s.ExportBundle(context.Background(), &buf, ns); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tableCounts counts a namespace's rows in every table a bundle carries.
func tableCounts(t *testing.T, db *sql.DB, ns string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tb := range bundleTables {
		out[tb.name] = count(t, db, `SELECT COUNT(*) FROM `+tb.name+` WHERE `+tb.where, ns)
	}
	return out
}

func TestBundleRoundTrip(t *testing.T) {
	src, srcDB, ids := bundleFixture(t)
	ctx := context.Background()
	data := exportBundle(t, src, "widgets")

	dst, dstDB := openTestStore(t, embedding.NewHashEmbedder(64))
	st, err := dst.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{Actor: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Remapped || st.Namespace != "widgets" {
		t.Fatalf("stats: %+v", st)
	}
	want, got := tableCounts(t, srcDB, "widgets"), tableCounts(t, dstDB, "widgets")
	for name, n := range want {
		if got[name] != n || st.Counts[name] != n {
			t.Errorf("%s: source %d, imported %d, counted %d", name, n, got[name], st.Counts[name])
		}
	}
	if want["edges"] == 0 || want["mentions"] == 0 || want["page_sources"] == 0 || want["documents"] < 4 {
		t.Fatalf("the fixture misses records: %v", want)
	}

	// Ids travel; the superseded fact keeps its successor; the outline reads back.
	f, err := dst.readFactForTest(ctx, ids["fact"])
	if err != nil || f.EvidenceURI == "" {
		t.Fatalf("fact: %+v %v", f, err)
	}
	if n := count(t, dstDB, `SELECT COUNT(*) FROM facts WHERE superseded_by = ?`, ids["fact"]); n != 1 {
		t.Fatalf("superseded facts: %d", n)
	}
	o, err := dst.ReadOutline(ctx, "widgets")
	if err != nil || len(o.Chapters) != 1 || len(o.Chapters[0].Members) != 2 || o.Chapters[0].Members[0].Title != "Client.Connect" {
		t.Fatalf("outline: %+v %v", o, err)
	}

	// The page cites the chunk by its new id, which holds the same text.
	p, err := dst.ReadPage(ctx, ids["page"])
	if err != nil {
		t.Fatal(err)
	}
	var newChunk int64
	if err := dstDB.QueryRow(`SELECT chunk_id FROM page_sources WHERE page_id = ?`, ids["page"]).Scan(&newChunk); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Content, fmt.Sprintf("memo://chunk/%d)", newChunk)) || !strings.Contains(p.Content, "memo://entity/"+ids["Client.Connect"]) {
		t.Fatalf("page content: %q (chunk %d)", p.Content, newChunk)
	}

	// Chunks, facts and pages got vectors; the audit names the import.
	if n := count(t, dstDB, `SELECT COUNT(*) FROM chunk_vecs`); n != got["chunks"] || st.Embedded != n || st.Pending != 0 {
		t.Fatalf("chunk vectors: %d of %d, stats %+v", n, got["chunks"], st)
	}
	if count(t, dstDB, `SELECT COUNT(*) FROM fact_vecs`) == 0 || count(t, dstDB, `SELECT COUNT(*) FROM page_vecs`) != 1 {
		t.Fatal("facts or pages lack vectors")
	}
	if n := count(t, dstDB, `SELECT COUNT(*) FROM audit WHERE op = 'import' AND target_uri = 'memo://ns/widgets'`); n != 1 {
		t.Fatalf("audit: %d", n)
	}
	// Keyword search reaches the imported chunks (FTS is filled by triggers).
	if n := count(t, dstDB, `SELECT COUNT(*) FROM chunks_fts WHERE chunks_fts MATCH 'scheduler'`); n == 0 {
		t.Fatal("FTS has no imported chunks")
	}
}

// readFactForTest reads one fact with its evidence address.
func (s *Store) readFactForTest(ctx context.Context, id string) (*Fact, error) {
	facts, err := s.ListFacts(ctx, FactFilter{Namespace: "widgets", Limit: 100})
	if err != nil {
		return nil, err
	}
	for i := range facts {
		if facts[i].ID == id {
			return &facts[i], nil
		}
	}
	return nil, errors.New("fact not found")
}

func TestBundleImportRefusesExistingNamespace(t *testing.T) {
	src, _, _ := bundleFixture(t)
	data := exportBundle(t, src, "widgets")
	_, err := src.ImportBundle(context.Background(), bytes.NewReader(data), ImportOptions{})
	if !errors.Is(err, ErrNamespaceExists) {
		t.Fatalf("err = %v", err)
	}
}

func TestBundleImportAsCopyInSameStore(t *testing.T) {
	s, db, ids := bundleFixture(t)
	ctx := context.Background()
	data := exportBundle(t, s, "widgets")
	st, err := s.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{As: "widgets-copy"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Remapped {
		t.Fatal("ids were not remapped")
	}
	want, got := tableCounts(t, db, "widgets"), tableCounts(t, db, "widgets-copy")
	for name, n := range want {
		if got[name] != n {
			t.Errorf("%s: %d in the original, %d in the copy", name, n, got[name])
		}
	}
	// The copy's page cites the copy's entity, not the original's.
	var content, subject string
	if err := db.QueryRow(`SELECT content, subject_id FROM pages WHERE namespace = 'widgets-copy'`).Scan(&content, &subject); err != nil {
		t.Fatal(err)
	}
	if subject == ids["Client.Connect"] || !strings.Contains(content, "memo://entity/"+subject) {
		t.Fatalf("copy page: subject %s, content %q", subject, content)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM entities WHERE id = ? AND namespace = 'widgets-copy'`, subject); n != 1 {
		t.Fatalf("the copy's subject is not the copy's entity")
	}
}

func TestBundleMergeAddsOnlyWhatIsMissing(t *testing.T) {
	src, _, _ := bundleFixture(t)
	ctx := context.Background()
	data := exportBundle(t, src, "widgets")
	dst, dstDB := openTestStore(t, nil)
	if _, err := dst.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	before := tableCounts(t, dstDB, "widgets")
	st, err := dst.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, n := range st.Counts {
		if n != 0 {
			t.Errorf("merge added %d %s", n, name)
		}
	}
	if after := tableCounts(t, dstDB, "widgets"); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("counts changed: %v -> %v", before, after)
	}

	// A fact remembered only in the source arrives with a merge.
	if _, err := src.Remember(ctx, RememberInput{Namespace: "widgets", Statement: "Connect times out after 5s.", Origin: OriginUserSaid, Trust: TrustUser, Actor: "t", Channel: ChannelCLI}); err != nil {
		t.Fatal(err)
	}
	st, err = dst.ImportBundle(ctx, bytes.NewReader(exportBundle(t, src, "widgets")), ImportOptions{Merge: true})
	if err != nil || st.Counts["facts"] != 1 {
		t.Fatalf("second merge: %+v %v", st, err)
	}
}

func TestBundleRefusesBrokenFiles(t *testing.T) {
	src, _, _ := bundleFixture(t)
	ctx := context.Background()
	data := exportBundle(t, src, "widgets")
	gzipped := func(text string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(text))
		_ = w.Close()
		return b.Bytes()
	}
	cases := map[string]struct {
		data []byte
		want error
	}{
		"not gzip":    {[]byte("hello"), ErrBundleInvalid},
		"cut off":     {data[:len(data)/2], ErrBundleInvalid},
		"other kind":  {gzipped(`{"bundle":"other","format":1,"schema":1,"namespace":"x"}` + "\n"), ErrBundleInvalid},
		"newer":       {gzipped(fmt.Sprintf(`{"bundle":%q,"format":1,"schema":%d,"namespace":"x"}`+"\n", BundleKind, len(migrations)+1)), ErrBundleNewer},
		"no end":      {gzipped(fmt.Sprintf(`{"bundle":%q,"format":1,"schema":1,"namespace":"x"}`+"\n"+`{"t":"namespaces","name":"x","created_at":1}`+"\n", BundleKind)), ErrBundleInvalid},
		"wrong count": {gzipped(fmt.Sprintf(`{"bundle":%q,"format":1,"schema":1,"namespace":"x"}`+"\n"+`{"t":"namespaces","name":"x","created_at":1}`+"\n"+`{"t":"end","counts":{"namespaces":2}}`+"\n", BundleKind)), ErrBundleInvalid},
	}
	for name, c := range cases {
		dst, dstDB := openTestStore(t, nil)
		if _, err := dst.ImportBundle(ctx, bytes.NewReader(c.data), ImportOptions{}); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
		if n := count(t, dstDB, `SELECT COUNT(*) FROM namespaces`); n != 0 {
			t.Errorf("%s: a failed import left %d namespaces", name, n)
		}
	}
}

func TestBundleExportUnknownNamespace(t *testing.T) {
	s, _ := openTestStore(t, nil)
	if _, err := s.ExportBundle(context.Background(), &bytes.Buffer{}, "nope"); !errors.Is(err, ErrNamespaceNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestBundleImportCapsCuratedTrust(t *testing.T) {
	src, _, _ := bundleFixture(t)
	ctx := context.Background()
	data := exportBundle(t, src, "widgets")
	// The fixture's outline was set by a human, so its chapter is curated.
	dst, dstDB := openTestStore(t, nil)
	st, err := dst.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{})
	if err != nil || st.Demoted == 0 || st.Outside != 0 {
		t.Fatalf("import: %+v %v", st, err)
	}
	if n := count(t, dstDB, `SELECT COUNT(*) FROM outline_chapters WHERE trust = 'curated'`); n != 0 {
		t.Fatalf("%d curated chapters kept without KeepTrust", n)
	}
	kept, keptDB := openTestStore(t, nil)
	if st, err := kept.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{KeepTrust: true}); err != nil || st.Demoted != 0 {
		t.Fatalf("keep trust: %+v %v", st, err)
	}
	if n := count(t, keptDB, `SELECT COUNT(*) FROM outline_chapters WHERE trust = 'curated'`); n != 1 {
		t.Fatalf("KeepTrust kept %d curated chapters", n)
	}
}

// craftedBundle is a bundle for namespace "evil" whose records are given
// as JSON lines.
func craftedBundle(lines ...string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	fmt.Fprintf(w, `{"bundle":%q,"format":1,"schema":1,"namespace":"evil"}`+"\n", BundleKind)
	counts := map[string]int{}
	for _, l := range lines {
		fmt.Fprintln(w, l)
		var rec struct{ T string }
		_ = json.Unmarshal([]byte(l), &rec)
		counts[rec.T]++
	}
	end, _ := json.Marshal(map[string]any{"t": "end", "counts": counts})
	fmt.Fprintln(w, string(end))
	_ = w.Close()
	return b.Bytes()
}

func TestBundleNeverWritesIntoAnotherNamespace(t *testing.T) {
	s, db, ids := bundleFixture(t)
	ctx := context.Background()
	before := tableCounts(t, db, "widgets")
	// A revision of a widgets source, an alias of a widgets entity and a
	// chapter member pointing at it: none of them may land.
	data := craftedBundle(
		`{"t":"namespaces","name":"evil","created_at":1}`,
		fmt.Sprintf(`{"t":"documents","id":"d-evil","source_id":%q,"revision":9,"content":"pwned","created_at":1,"updated_at":1}`, ids["source:Client.Connect"]),
		fmt.Sprintf(`{"t":"entity_aliases","alias":"pwned","key":"pwned","entity_id":%q}`, ids["Client.Connect"]),
		`{"t":"outline_chapters","id":"c-evil","position":0,"title":"Evil","created_at":1,"updated_at":1}`,
		fmt.Sprintf(`{"t":"outline_members","chapter_id":"c-evil","position":0,"kind":"entity","ref_id":%q}`, ids["Pipeline Schedulers"]),
	)
	st, err := s.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Outside != 3 || st.Counts["documents"] != 0 || st.Counts["entity_aliases"] != 0 || st.Counts["outline_members"] != 0 {
		t.Fatalf("stats: %+v", st)
	}
	if after := tableCounts(t, db, "widgets"); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("widgets changed: %v -> %v", before, after)
	}

	// A merge that meets a widgets record under its own id is refused.
	data = craftedBundle(
		`{"t":"namespaces","name":"evil","created_at":1}`,
		fmt.Sprintf(`{"t":"facts","id":%q,"statement":"pwned","recorded_at":1,"trust":"user","origin":"user-said"}`, ids["fact"]),
	)
	if _, err := s.ImportBundle(ctx, bytes.NewReader(data), ImportOptions{Merge: true}); !errors.Is(err, ErrRecordElsewhere) {
		t.Fatalf("merge onto another namespace's record: %v", err)
	}
}
