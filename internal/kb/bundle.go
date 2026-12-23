package kb

import (
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/kKEo/memors/internal/embedding"
)

// A namespace bundle is one namespace, with nothing lost, in one portable
// file: gzip'd JSON Lines. The first line is a BundleHeader, then one
// record per line, {"t":"<table>", <column>: <value>, ...}, parents before
// children, and last an {"t":"end"} record with the counts, so a cut-off
// file is told apart from a complete one. Vectors are left out (they belong
// to a model and are rebuilt on import), and so are logs, jobs and audit.
//
// Text ids are UUIDv7 and travel as they are, so memo:// addresses still
// resolve in another knowledge base. Chunk ids are integers that the
// target assigns: a chunk's id in the bundle is only a key that the
// records pointing at it use, and import maps it to the new id.

// BundleKind and BundleFormat name the file format in the header.
const (
	BundleKind   = "memors-namespace"
	BundleFormat = 1
)

// BundleHeader is the first line of a bundle.
type BundleHeader struct {
	Bundle     string `json:"bundle"`
	Format     int    `json:"format"`
	Schema     int    `json:"schema"`
	Namespace  string `json:"namespace"`
	ExportedAt int64  `json:"exported_at"`
}

// BundleStats says what an export wrote or an import added.
type BundleStats struct {
	Namespace string         `json:"namespace"`
	Counts    map[string]int `json:"counts"`            // records written or added, per table
	Skipped   map[string]int `json:"skipped,omitempty"` // --merge: records already there
	Remapped  bool           `json:"remapped,omitempty"`
	Demoted   int            `json:"demoted,omitempty"`  // records the bundle marked curated, stored as user
	Outside   int            `json:"outside,omitempty"`  // references to records the bundle does not hold, left out
	Embedded  int            `json:"embedded,omitempty"` // chunk vectors made during import
	Pending   int            `json:"pending,omitempty"`  // chunk vectors left for backfill
}

// Count returns a table's count.
func (b *BundleStats) Count(table string) int { return b.Counts[table] }

// bundleTable says how one table travels.
type bundleTable struct {
	name    string
	where   string   // selects the namespace's rows; one ? for the namespace
	order   string   // ORDER BY, so parents come before the rows that need them
	nsCol   string   // column holding the namespace name
	textID  bool     // "id" is a UUID
	intID   bool     // "id" is an INTEGER the target assigns
	refs    []string // columns holding text ids of other records
	optRefs []string // of refs, those that may be NULL
	chunks  []string // columns holding chunk ids
	needs   bool     // a chunk column that does not resolve drops the row (else it is set NULL)
	rewrite []string // text columns that may carry memo:// addresses
}

const (
	nsEntities = `SELECT id FROM entities WHERE namespace = ?`
	nsChunks   = `SELECT c.id FROM chunks c JOIN documents d ON d.id = c.document_id JOIN sources s ON s.id = d.source_id WHERE s.namespace = ?`
)

var bundleTables = []bundleTable{
	{name: "namespaces", where: `name = ?`, nsCol: "name"},
	{name: "sources", where: `namespace = ?`, order: "created_at, id", nsCol: "namespace", textID: true},
	{name: "documents", where: `source_id IN (SELECT id FROM sources WHERE namespace = ?)`, order: "source_id, revision", textID: true,
		refs: []string{"source_id", "superseded_by"}, optRefs: []string{"superseded_by"}, rewrite: []string{"content", "context"}},
	{name: "chunks", where: `id IN (` + nsChunks + `)`, order: "id", intID: true,
		refs: []string{"document_id"}, rewrite: []string{"text", "context_header"}},
	{name: "entities", where: `namespace = ?`, order: "created_at, id", nsCol: "namespace", textID: true, refs: []string{"summary_page_id"}, optRefs: []string{"summary_page_id"}},
	{name: "entity_aliases", where: `entity_id IN (` + nsEntities + `)`, order: "entity_id, key", refs: []string{"entity_id"}},
	{name: "mentions", where: `entity_id IN (` + nsEntities + `)`, order: "entity_id, chunk_id", refs: []string{"entity_id"}, chunks: []string{"chunk_id"}, needs: true},
	{name: "edges", where: `src IN (` + nsEntities + `)`, order: "id", intID: true, refs: []string{"src", "dst"}, chunks: []string{"evidence_chunk_id"}},
	{name: "facts", where: `namespace = ?`, order: "recorded_at, id", nsCol: "namespace", textID: true,
		refs: []string{"subject_entity_id", "superseded_by"}, optRefs: []string{"subject_entity_id", "superseded_by"}, chunks: []string{"evidence_chunk_id"}, rewrite: []string{"statement"}},
	{name: "outline_chapters", where: `namespace = ?`, order: "position, id", nsCol: "namespace", textID: true},
	{name: "outline_members", where: `chapter_id IN (SELECT id FROM outline_chapters WHERE namespace = ?)`, order: "chapter_id, position", refs: []string{"chapter_id", "ref_id"}},
	{name: "pages", where: `namespace = ?`, order: "built_at, id", nsCol: "namespace", textID: true, refs: []string{"subject_id"}, optRefs: []string{"subject_id"}, rewrite: []string{"content"}},
	{name: "page_sources", where: `page_id IN (SELECT id FROM pages WHERE namespace = ?)`, order: "page_id, chunk_id", refs: []string{"page_id"}, chunks: []string{"chunk_id"}, needs: true},
	{name: "page_deps", where: `page_id IN (SELECT id FROM pages WHERE namespace = ?)`, order: "page_id, dep_page_id", refs: []string{"page_id", "dep_page_id"}},
	{name: "experts", where: `namespace = ?`, order: "created_at, id", nsCol: "namespace", textID: true},
	{name: "merge_candidates", where: `a IN (` + nsEntities + `)`, order: "id", intID: true, refs: []string{"a", "b"}},
}

// ErrNamespaceNotFound is returned when an export names a namespace the
// knowledge base does not have.
var ErrNamespaceNotFound = errors.New("namespace not found")

// ExportBundle writes namespace ns as a gzip'd bundle to w, from one
// consistent snapshot.
func (s *Store) ExportBundle(ctx context.Context, w io.Writer, ns string) (*BundleStats, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM namespaces WHERE name = ?`, ns).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %q", ErrNamespaceNotFound, ns)
		}
		return nil, err
	}
	gz := gzip.NewWriter(w)
	enc := json.NewEncoder(gz)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(BundleHeader{Bundle: BundleKind, Format: BundleFormat, Schema: len(migrations), Namespace: ns, ExportedAt: s.now().UnixMilli()}); err != nil {
		return nil, err
	}
	st := &BundleStats{Namespace: ns, Counts: map[string]int{}}
	for _, t := range bundleTables {
		n, err := exportTable(ctx, tx, enc, t, ns)
		if err != nil {
			return nil, fmt.Errorf("export %s: %w", t.name, err)
		}
		st.Counts[t.name] = n
	}
	if err := enc.Encode(map[string]any{"t": "end", "counts": st.Counts}); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return st, nil
}

func exportTable(ctx context.Context, tx *sql.Tx, enc *json.Encoder, t bundleTable, ns string) (int, error) {
	q := `SELECT * FROM ` + t.name + ` WHERE ` + t.where
	if t.order != "" {
		q += ` ORDER BY ` + t.order
	}
	rows, err := tx.QueryContext(ctx, q, ns)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	n := 0
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		rec := make(map[string]any, len(cols)+1)
		rec["t"] = t.name
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				vals[i] = string(b)
			}
			rec[c] = vals[i]
		}
		if err := enc.Encode(rec); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// ImportOptions steers ImportBundle.
type ImportOptions struct {
	As    string // import under this namespace instead of the bundle's own
	Merge bool   // add what is missing to a namespace that exists
	// KeepTrust keeps the bundle's curated trust. Without it, curated
	// records are stored as user: a bundle is a file anyone can write, so it
	// cannot vouch for itself.
	KeepTrust bool
	Actor     string
	Channel   string
}

// ErrNamespaceExists is returned when an import would land on a namespace
// that exists and neither As nor Merge was given.
var ErrNamespaceExists = errors.New("namespace already exists")

// ErrBundleNewer is returned for a bundle made by a newer schema.
var ErrBundleNewer = errors.New("bundle made by a newer memors-mcp")

// ErrRecordElsewhere is returned when a merge meets one of its records in
// another namespace.
var ErrRecordElsewhere = errors.New("the bundle holds a record of another namespace")

// ErrBundleInvalid is returned for a file that is not a complete bundle.
var ErrBundleInvalid = errors.New("not a complete namespace bundle")

// readBundle reads and checks a whole bundle.
func readBundle(r io.Reader) (BundleHeader, map[string][]map[string]any, error) {
	var h BundleHeader
	gz, err := gzip.NewReader(r)
	if err != nil {
		return h, nil, fmt.Errorf("%w: %v", ErrBundleInvalid, err)
	}
	defer func() { _ = gz.Close() }()
	dec := json.NewDecoder(gz)
	dec.UseNumber()
	if err := dec.Decode(&h); err != nil {
		return h, nil, fmt.Errorf("%w: header: %v", ErrBundleInvalid, err)
	}
	if h.Bundle != BundleKind {
		return h, nil, fmt.Errorf("%w: header names %q", ErrBundleInvalid, h.Bundle)
	}
	if h.Format != BundleFormat {
		return h, nil, fmt.Errorf("%w: format %d, this memors-mcp reads format %d", ErrBundleInvalid, h.Format, BundleFormat)
	}
	if h.Schema > len(migrations) {
		return h, nil, fmt.Errorf("%w (schema %d > %d); upgrade memors-mcp", ErrBundleNewer, h.Schema, len(migrations))
	}
	if h.Namespace == "" {
		return h, nil, fmt.Errorf("%w: header has no namespace", ErrBundleInvalid)
	}
	known := map[string]bool{}
	for _, t := range bundleTables {
		known[t.name] = true
	}
	recs := map[string][]map[string]any{}
	for {
		var rec map[string]any
		if err := dec.Decode(&rec); err != nil {
			if errors.Is(err, io.EOF) {
				return h, nil, fmt.Errorf("%w: it ends before its end record (cut off?)", ErrBundleInvalid)
			}
			return h, nil, fmt.Errorf("%w: %v", ErrBundleInvalid, err)
		}
		t, _ := rec["t"].(string)
		if t == "end" {
			counts, _ := rec["counts"].(map[string]any)
			for name, rows := range recs {
				if want := asInt(counts[name]); want != int64(len(rows)) {
					return h, nil, fmt.Errorf("%w: %d %s records, the end record says %d", ErrBundleInvalid, len(rows), name, want)
				}
			}
			return h, recs, nil
		}
		if !known[t] {
			return h, nil, fmt.Errorf("%w: unknown record type %q", ErrBundleInvalid, t)
		}
		delete(rec, "t")
		recs[t] = append(recs[t], rec)
	}
}

func asInt(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, _ := n.Int64()
		return i
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

// dbValue turns a decoded JSON value into what database/sql takes.
func dbValue(v any) any {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
		f, _ := n.Float64()
		return f
	}
	return v
}

var bundleMemoRef = regexp.MustCompile(`memo://(chunk|doc|source|page|entity|fact|chapter|expert)/([0-9A-Za-z-]+)`)

// importer carries one import's state.
type importer struct {
	tx      *sql.Tx
	target  string
	merge   bool
	ids     map[string]string // bundle text id -> id in the target
	chunks  map[int64]int64   // bundle chunk id -> chunk id in the target
	dropped map[string]bool   // records skipped, so the rows needing them are skipped too
	held    map[string]bool   // every text id the bundle holds
	keep    bool              // keep curated trust
	cols    map[string]map[string]bool
	later   []laterRewrite // rows whose text names chunks, fixed once chunks exist
	st      *BundleStats
	newCh   []int64
	newFact []string
	newPage []string
}

type laterRewrite struct {
	table, col string
	key        any // id of the row
}

// ImportBundle loads a bundle read from r, in one transaction: a failure
// leaves the knowledge base as it was.
func (s *Store) ImportBundle(ctx context.Context, r io.Reader, opts ImportOptions) (*BundleStats, error) {
	h, recs, err := readBundle(r)
	if err != nil {
		return nil, err
	}
	target := h.Namespace
	if opts.As != "" {
		target = opts.As
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// documents and facts point at later rows (superseded_by): check the
	// foreign keys once, at commit.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return nil, err
	}
	var one int
	switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM namespaces WHERE name = ?`, target).Scan(&one); {
	case err == nil && !opts.Merge:
		return nil, fmt.Errorf("%w: %q", ErrNamespaceExists, target)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	im := &importer{tx: tx, target: target, merge: opts.Merge, ids: map[string]string{}, chunks: map[int64]int64{},
		dropped: map[string]bool{}, cols: map[string]map[string]bool{}, held: map[string]bool{}, keep: opts.KeepTrust,
		st: &BundleStats{Namespace: target, Counts: map[string]int{}, Skipped: map[string]int{}}}
	for _, t := range bundleTables {
		if t.textID {
			for _, rec := range recs[t.name] {
				if id, ok := rec["id"].(string); ok {
					im.held[id] = true
				}
			}
		}
	}
	if !opts.Merge {
		clash, err := im.idsClash(ctx, recs)
		if err != nil {
			return nil, err
		}
		if clash {
			// The records are already in this knowledge base (a copy under
			// another name): every one gets a new id.
			im.st.Remapped = true
			for _, t := range bundleTables {
				if !t.textID {
					continue
				}
				for _, rec := range recs[t.name] {
					if id, ok := rec["id"].(string); ok {
						im.ids[id] = uuid.Must(uuid.NewV7()).String()
					}
				}
			}
		}
	}
	for _, t := range bundleTables {
		if err := im.table(ctx, t, recs[t.name]); err != nil {
			return nil, fmt.Errorf("import %s: %w", t.name, err)
		}
	}
	if err := im.fixChunkAddresses(ctx); err != nil {
		return nil, err
	}
	nowMs := s.now().UnixMilli()
	if opts.Channel == "" {
		opts.Channel = ChannelCLI
	}
	detail := map[string]any{"from": h.Namespace, "merge": opts.Merge, "remapped": im.st.Remapped, "counts": im.st.Counts,
		"keep_trust": opts.KeepTrust, "demoted": im.st.Demoted, "outside": im.st.Outside}
	if err := writeAudit(ctx, tx, s.metrics, nowMs, opts.Actor, opts.Channel, "import", "memo://ns/"+target, detail); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("the bundle refers to records it does not hold: %w", err)
	}
	if len(im.newCh) > 0 {
		if _, err := s.enqueueEmbed(ctx, im.newCh, "import"); err != nil {
			return im.st, err
		}
		im.st.Pending = len(im.newCh)
	}
	if s.embedder != nil {
		n, err := s.Backfill(ctx)
		im.st.Embedded = n
		im.st.Pending = max(0, im.st.Pending-n)
		if err != nil {
			return im.st, err
		}
		s.embedImported(ctx, im.newFact, im.newPage)
	}
	return im.st, nil
}

// idsClash reports whether any of the bundle's text ids is already taken.
func (im *importer) idsClash(ctx context.Context, recs map[string][]map[string]any) (bool, error) {
	for _, t := range bundleTables {
		if !t.textID {
			continue
		}
		for _, rec := range recs[t.name] {
			var one int
			err := im.tx.QueryRowContext(ctx, `SELECT 1 FROM `+t.name+` WHERE id = ?`, rec["id"]).Scan(&one)
			if err == nil {
				return true, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
		}
	}
	return false, nil
}

func (im *importer) columns(ctx context.Context, table string) (map[string]bool, error) {
	if c, ok := im.cols[table]; ok {
		return c, nil
	}
	rows, err := im.tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		c[name] = true
	}
	im.cols[table] = c
	return c, rows.Err()
}

func (im *importer) table(ctx context.Context, t bundleTable, recs []map[string]any) error {
	have, err := im.columns(ctx, t.name)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		ok, err := im.row(ctx, t, have, rec)
		if err != nil {
			return err
		}
		if ok {
			im.st.Counts[t.name]++
		} else {
			im.st.Skipped[t.name]++
		}
	}
	return nil
}

// row inserts one record; false when it was skipped.
func (im *importer) row(ctx context.Context, t bundleTable, have map[string]bool, rec map[string]any) (bool, error) {
	ownID, _ := rec["id"].(string)
	var oldChunk int64
	if t.intID {
		oldChunk = asInt(rec["id"])
		delete(rec, "id")
	}
	if t.nsCol != "" {
		rec[t.nsCol] = im.target
	}
	for _, c := range t.refs {
		v, _ := rec[c].(string)
		if v == "" {
			continue
		}
		if im.dropped[v] {
			if t.textID {
				im.dropped[ownID] = true
			}
			return false, nil
		}
		overview := t.name == "pages" && c == "subject_id" && v == OverviewSubject
		if !im.held[v] && !overview {
			// A record the bundle does not hold: maybe one of another
			// namespace. It is never linked to.
			im.st.Outside++
			if slices.Contains(t.optRefs, c) {
				rec[c] = nil
				continue
			}
			if t.textID {
				im.dropped[ownID] = true
			}
			return false, nil
		}
		if n, ok := im.ids[v]; ok {
			rec[c] = n
		}
	}
	if tr, ok := rec["trust"].(string); ok && tr == TrustCurated && !im.keep {
		rec["trust"] = TrustUser
		im.st.Demoted++
	}
	for _, c := range t.chunks {
		if rec[c] == nil {
			continue
		}
		if n, ok := im.chunks[asInt(rec[c])]; ok {
			rec[c] = n
		} else if t.needs {
			return false, nil
		} else {
			rec[c] = nil
		}
	}
	if t.textID {
		if n, ok := im.ids[ownID]; ok {
			rec["id"] = n
		}
	}
	names, args := make([]string, 0, len(rec)), make([]any, 0, len(rec))
	for c, v := range rec {
		if !have[c] {
			continue
		}
		if s, ok := v.(string); ok && slices.Contains(t.rewrite, c) {
			v = im.rewrite(s)
		}
		names = append(names, c)
		args = append(args, dbValue(v))
	}
	q := `INSERT INTO ` + t.name + ` (` + strings.Join(names, ", ") + `) VALUES (` + strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ") + `)`
	if im.merge {
		q += ` ON CONFLICT DO NOTHING`
	}
	res, err := im.tx.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, im.skipped(ctx, t, rec, ownID, oldChunk)
	}
	newKey := rec["id"]
	if t.intID {
		id, err := res.LastInsertId()
		if err != nil {
			return false, err
		}
		newKey = id
		if t.name == "chunks" {
			im.chunks[oldChunk] = id
			im.newCh = append(im.newCh, id)
		}
	}
	for _, c := range t.rewrite {
		if s, ok := rec[c].(string); ok && strings.Contains(s, "memo://chunk/") {
			im.later = append(im.later, laterRewrite{table: t.name, col: c, key: newKey})
		}
	}
	switch t.name {
	case "facts":
		if rec["deleted_at"] == nil && rec["invalidated_at"] == nil {
			im.newFact = append(im.newFact, rec["id"].(string))
		}
	case "pages":
		if rec["deleted_at"] == nil {
			im.newPage = append(im.newPage, rec["id"].(string))
		}
	}
	return true, nil
}

// skipped handles a merge record the target already has: it maps the
// bundle's record to the one there, or marks it dropped so the rows that
// need it are skipped too.
func (im *importer) skipped(ctx context.Context, t bundleTable, rec map[string]any, ownID string, oldChunk int64) error {
	var q string
	var args []any
	switch t.name {
	case "chunks":
		var id int64
		err := im.tx.QueryRowContext(ctx, `SELECT id FROM chunks WHERE document_id = ? AND ord = ?`, rec["document_id"], dbValue(rec["ord"])).Scan(&id)
		if err == nil {
			im.chunks[oldChunk] = id
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return nil
	case "entities":
		q, args = `SELECT id FROM entities WHERE namespace = ? AND key = ?`, []any{im.target, rec["key"]}
	case "sources":
		q, args = `SELECT id FROM sources WHERE namespace = ? AND uri = ?`, []any{im.target, rec["uri"]}
	case "documents":
		q, args = `SELECT id FROM documents WHERE source_id = ? AND revision = ?`, []any{rec["source_id"], dbValue(rec["revision"])}
	}
	if !t.textID || ownID == "" {
		return nil
	}
	var ns string
	q2 := `SELECT namespace FROM ` + t.name + ` WHERE id = ?`
	if t.name == "documents" {
		q2 = `SELECT s.namespace FROM documents d JOIN sources s ON s.id = d.source_id WHERE d.id = ?`
	}
	err := im.tx.QueryRowContext(ctx, q2, rec["id"]).Scan(&ns)
	if err == nil {
		if ns != im.target {
			return fmt.Errorf("%w: %s %s belongs to namespace %q; import it under a new name with --as <name>, without --merge",
				ErrRecordElsewhere, strings.TrimSuffix(t.name, "s"), ownID, ns)
		}
		return nil // the same record is there
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if q != "" {
		var id string
		err := im.tx.QueryRowContext(ctx, q, args...).Scan(&id)
		if err == nil {
			im.ids[ownID] = id
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	im.dropped[ownID] = true
	return nil
}

// rewrite points the memo:// addresses in a text at the records' ids in
// the target. Chunk addresses are fixed later, once the chunks exist.
func (im *importer) rewrite(s string) string {
	if len(im.ids) == 0 || !strings.Contains(s, "memo://") {
		return s
	}
	return bundleMemoRef.ReplaceAllStringFunc(s, func(m string) string {
		sub := bundleMemoRef.FindStringSubmatch(m)
		if sub[1] == "chunk" {
			return m
		}
		if n, ok := im.ids[sub[2]]; ok {
			return "memo://" + sub[1] + "/" + n
		}
		return m
	})
}

func (im *importer) fixChunkAddresses(ctx context.Context) error {
	for _, l := range im.later {
		var text string
		if err := im.tx.QueryRowContext(ctx, `SELECT `+l.col+` FROM `+l.table+` WHERE id = ?`, l.key).Scan(&text); err != nil {
			return err
		}
		fixed := bundleMemoRef.ReplaceAllStringFunc(text, func(m string) string {
			sub := bundleMemoRef.FindStringSubmatch(m)
			if sub[1] != "chunk" {
				return m
			}
			old, err := strconv.ParseInt(sub[2], 10, 64)
			if err != nil {
				return m
			}
			if n, ok := im.chunks[old]; ok {
				return "memo://chunk/" + strconv.FormatInt(n, 10)
			}
			return m
		})
		if fixed == text {
			continue
		}
		if _, err := im.tx.ExecContext(ctx, `UPDATE `+l.table+` SET `+l.col+` = ? WHERE id = ?`, fixed, l.key); err != nil {
			return err
		}
	}
	return nil
}

// embedImported makes vectors for imported facts and pages; best effort,
// as when they are written: a failure leaves them keyword-only.
func (s *Store) embedImported(ctx context.Context, facts, pages []string) {
	modelID, err := s.ensureModel(ctx)
	if err != nil {
		return
	}
	embed := func(ids []string, query, insert string) {
		for start := 0; start < len(ids); start += embedBatchSize {
			batch := ids[start:min(start+embedBatchSize, len(ids))]
			texts := make([]string, len(batch))
			for i, id := range batch {
				if err := s.db.QueryRowContext(ctx, query, id).Scan(&texts[i]); err != nil {
					return
				}
			}
			vecs, err := s.embedder.EmbedBatch(ctx, texts, embedding.RoleDocument)
			if err != nil || len(vecs) != len(batch) {
				return
			}
			for i, id := range batch {
				_, _ = s.db.ExecContext(ctx, insert, id, modelID, EncodeVector(vecs[i]))
			}
		}
	}
	embed(facts, `SELECT statement FROM facts WHERE id = ?`, `INSERT OR REPLACE INTO fact_vecs(fact_id, model_id, embedding) VALUES (?,?,?)`)
	embed(pages, `SELECT title || char(10) || content FROM pages WHERE id = ?`, `INSERT OR REPLACE INTO page_vecs(page_id, model_id, embedding) VALUES (?,?,?)`)
}
