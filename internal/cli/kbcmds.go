package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kKEo/memors/internal/compact"
	"github.com/kKEo/memors/internal/embedding"
	"github.com/kKEo/memors/internal/eval"
	"github.com/kKEo/memors/internal/kb"
	"github.com/kKEo/memors/internal/obs"
	"github.com/kKEo/memors/internal/rerank"
	"github.com/kKEo/memors/internal/retrieve"
	"github.com/kKEo/memors/internal/ui"
)

// openStore resolves the configuration and opens the knowledge base. embedder
// may be nil (keyword-only writes; vectors are queued).
func openStore(ctx context.Context, stderr io.Writer, opts kb.Options, embedder embedding.Embedder) (*kb.Store, func(), error) {
	cfg, err := ResolveConfig(os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	db, err := kb.Open(ctx, cfg.KBDir, cfg.DBName, opts)
	if err != nil {
		return nil, nil, err
	}
	return kb.NewStore(db, embedder), func() { db.Close() }, nil
}

// loadEmbedder builds the real embedder unless the caller asked to skip
// embedding; a failure degrades to "queue the vectors" with a warning.
func loadEmbedder(ctx context.Context, want bool, stderr io.Writer) (embedding.Embedder, func()) {
	if !want {
		return nil, func() {}
	}
	e, cleanup, err := buildEmbedder(ctx)
	if err != nil {
		slog.Warn("embedding unavailable; vectors will be queued for `memors-mcp backfill`", "err", err)
		return nil, func() {}
	}
	return e, cleanup
}

func runIngest(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "default", "namespace (shelf) to write to")
	kind := fs.String("kind", kb.KindDoc, "doc|note|code|conversation")
	uri := fs.String("uri", "", "where the content came from (URL); default for a file: its file:// path")
	title := fs.String("title", "", "title (default: first heading or file name)")
	library := fs.String("library", "", "library the docs belong to, e.g. grpc/grpc-go")
	version := fs.String("version", "", "version, tag or commit the content belongs to")
	trust := fs.String("trust", kb.TrustUser, "user|curated (CLI writes default to user)")
	origin := fs.String("origin", "", "web|user-said|agent-derived (default: web when --uri is set, else user-said)")
	docCtx := fs.String("context", "", "one sentence of context prepended to every chunk")
	embed := fs.Bool("embed", true, "embed chunks now (false: queue vectors for `memors-mcp backfill`)")
	tags := fs.String("tags", "", "comma-separated tags for new sources")
	ext := fs.String("ext", "md", "with a directory: comma-separated file extensions to take (ignored with --kind code)")
	keepGoing := fs.Bool("keep-going", false, "skip empty files and carry on after a file fails, instead of stopping at the first")
	maxBytes := fs.Int64("max-bytes", 0, "skip files larger than this many bytes (0: no limit)")
	asJSON := fs.Bool("json", false, "print one JSON object per file, then a summary object (JSON Lines)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp ingest <file|dir|-> [flags]")
	}
	if *trust != kb.TrustUser && *trust != kb.TrustCurated {
		return fmt.Errorf("--trust must be user or curated (agent is reserved for tool calls)")
	}
	if *origin == "" {
		*origin = kb.OriginUserSaid
		if *uri != "" {
			*origin = kb.OriginWeb
		}
	}
	exts := map[string]bool{}
	for _, e := range splitCSV(*ext) {
		exts["."+strings.ToLower(strings.TrimPrefix(e, "."))] = true
	}

	// Files are listed first and read one at a time, so a large folder is
	// never held in memory.
	var paths []string
	target := positional[0]
	if target != "-" {
		info, err := os.Stat(target)
		if err != nil {
			return err
		}
		if info.IsDir() {
			err = filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					// Hidden folders (.git, .obsidian, .trash) hold no documents.
					if p != target && strings.HasPrefix(d.Name(), ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if d.Name() == "_index.md" || strings.HasPrefix(d.Name(), ".") || isExportTOC(p, d.Name()) {
					return nil
				}
				if *kind != kb.KindCode && !exts[strings.ToLower(filepath.Ext(d.Name()))] {
					return nil
				}
				paths = append(paths, p)
				return nil
			})
			if err != nil {
				return err
			}
		} else {
			paths = append(paths, target)
		}
		if len(paths) == 0 {
			return fmt.Errorf("nothing to ingest (no .%s files found)", strings.Join(splitCSV(*ext), ", ."))
		}
	}

	embedder, cleanup := loadEmbedder(ctx, *embed, stderr)
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()

	total := len(paths)
	if target == "-" {
		total = 1
	}
	runID, err := store.StartIngestRun(ctx, kb.IngestRunInput{Channel: kb.ChannelCLI, Actor: "cli", Namespace: *ns, Total: total})
	if err != nil {
		fmt.Fprintf(stderr, "warning: ingest run not tracked: %v\n", err)
	}
	track := func(it kb.IngestItem) {
		if runID == "" {
			return
		}
		if err := store.RecordIngestItem(ctx, runID, it); err != nil {
			fmt.Fprintf(stderr, "warning: ingest run not tracked: %v\n", err)
		}
	}
	finish := func(runErr error) error {
		if runID != "" {
			if err := store.FinishIngestRun(context.WithoutCancel(ctx), runID, runErr); err != nil {
				fmt.Fprintf(stderr, "warning: ingest run not tracked: %v\n", err)
			}
		}
		return runErr
	}

	enc := json.NewEncoder(stdout)
	// report prints one file's outcome: a JSON line, or the text line.
	report := func(line ingestLine, text string) {
		if *asJSON {
			_ = enc.Encode(line)
			return
		}
		fmt.Fprintln(stdout, text)
	}

	sum := ingestSummary{Summary: true}
	one := func(name, path, content string) error {
		fm, body := kb.ParseExported(content)
		memoKind, memoID, _ := kb.ParseURI(fm.MemoURI)
		if fm.Kind == "page" || memoKind == "page" {
			// A page from `export --md` is derived text: the knowledge base
			// rebuilds it from its sources, it is never ingested as a document.
			sum.Pages++
			report(ingestLine{Path: name, Status: "skipped", Reason: "derived page"}, "skipped (derived page)  "+name)
			return nil
		}
		if *keepGoing && strings.TrimSpace(body) == "" {
			sum.Skipped++
			report(ingestLine{Path: name, Status: "skipped", Reason: "empty"}, "skipped (empty)  "+name)
			return nil
		}
		if firstNonEmpty(fm.Kind, *kind) == kb.KindCode && fm.MemoURI == "" {
			body = fenceCode(name, body)
		}
		// A file is identified by where it lives, so ingesting it again
		// revises its source instead of adding another one. Front matter
		// from `export --md` and --uri still win.
		sourceURI := firstNonEmpty(fm.SourceURI, *uri)
		adopt := false
		if sourceURI == "" && path != "" && memoKind != "doc" {
			sourceURI = fileURI(path)
			adopt = true
		}
		in := kb.IngestInput{
			Namespace:    firstNonEmpty(fm.Namespace, *ns),
			Content:      body,
			Context:      firstNonEmpty(fm.Context, *docCtx),
			Trust:        *trust,
			Actor:        "cli",
			Channel:      kb.ChannelCLI,
			AdoptUnnamed: adopt,
			Source: kb.SourceInput{
				URI:     sourceURI,
				Title:   firstNonEmpty(fm.Title, *title, firstHeading(body), filepath.Base(name)),
				Kind:    firstNonEmpty(fm.Kind, *kind),
				Library: firstNonEmpty(fm.Library, *library),
				Version: firstNonEmpty(fm.Version, *version),
				Origin:  firstNonEmpty(fm.Origin, *origin),
				Tags:    splitCSV(*tags),
			},
		}
		if memoKind == "doc" {
			in.DocumentID = memoID
		}
		start := time.Now()
		res, err := store.Ingest(ctx, in)
		track(kb.IngestItemFor(name, len(body), time.Since(start), res, err))
		if err != nil {
			return err
		}
		line := ingestLine{Path: name, URI: res.URI, SourceURI: sourceURI, Revision: res.Revision, Chunks: res.Chunks, Pending: res.Pending}
		switch {
		case res.Dedup:
			sum.Unchanged++
			line.Status = "unchanged"
			report(line, fmt.Sprintf("unchanged  %s  %s", res.URI, name))
		default:
			sum.Written++
			sum.Pending += res.Pending
			line.Status = "revised"
			if res.Revision == 1 {
				line.Status = "new"
			}
			report(line, fmt.Sprintf("revision %d  %s  %s  (%d chunks, %d embedded, %d pending)", res.Revision, res.URI, name, res.Chunks, res.Embedded, res.Pending))
		}
		return nil
	}
	// fail handles a file that could not be read or stored: it ends the run,
	// or with --keep-going is reported and counted.
	fail := func(name string, err error) error {
		if !*keepGoing || ctx.Err() != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		sum.Failed++
		report(ingestLine{Path: name, Status: "error", Error: err.Error()}, fmt.Sprintf("failed  %s: %v", name, err))
		return nil
	}

	if target == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return finish(err)
		}
		if err := one("stdin", "", string(b)); err != nil {
			return finish(fmt.Errorf("stdin: %w", err))
		}
	}
	for _, p := range paths {
		if *maxBytes > 0 {
			if info, err := os.Stat(p); err == nil && info.Size() > *maxBytes {
				sum.Skipped++
				report(ingestLine{Path: p, Status: "skipped", Reason: fmt.Sprintf("larger than %d bytes", *maxBytes)}, fmt.Sprintf("skipped (larger than %d bytes)  %s", *maxBytes, p))
				continue
			}
		}
		b, err := os.ReadFile(p)
		if err == nil {
			err = one(p, p, string(b))
		}
		if err != nil {
			if err := fail(p, err); err != nil {
				return finish(err)
			}
		}
	}
	if *asJSON {
		_ = enc.Encode(sum)
	} else {
		fmt.Fprintf(stdout, "%d written, %d unchanged", sum.Written, sum.Unchanged)
		if sum.Pages > 0 {
			fmt.Fprintf(stdout, ", %d derived pages skipped", sum.Pages)
		}
		if sum.Skipped > 0 {
			fmt.Fprintf(stdout, ", %d skipped", sum.Skipped)
		}
		if sum.Failed > 0 {
			fmt.Fprintf(stdout, ", %d failed", sum.Failed)
		}
		if sum.Pending > 0 {
			fmt.Fprintf(stdout, ", %d chunk vectors pending (run `memors-mcp backfill`)", sum.Pending)
		}
		fmt.Fprintln(stdout)
	}
	if sum.Failed > 0 {
		return finish(fmt.Errorf("%d of %d files failed", sum.Failed, total))
	}
	return finish(nil)
}

// ingestLine is one file's outcome in `ingest --json` (JSON Lines).
type ingestLine struct {
	Path      string `json:"path"`
	URI       string `json:"uri,omitempty"`        // memo://doc/<id>
	SourceURI string `json:"source_uri,omitempty"` // what identifies the source
	Status    string `json:"status"`               // new | revised | unchanged | skipped | error
	Revision  int    `json:"revision,omitempty"`
	Chunks    int    `json:"chunks,omitempty"`
	Pending   int    `json:"pending,omitempty"`
	Reason    string `json:"reason,omitempty"` // why a file was skipped
	Error     string `json:"error,omitempty"`
}

// ingestSummary is the last line of `ingest --json`.
type ingestSummary struct {
	Summary   bool `json:"summary"`
	Written   int  `json:"written"`
	Unchanged int  `json:"unchanged"`
	Skipped   int  `json:"skipped"` // empty or too large
	Pages     int  `json:"derived_pages"`
	Failed    int  `json:"failed"`
	Pending   int  `json:"pending"` // chunk vectors left for backfill
}

// fileURI is the address a file on disk is known by: file:// and its
// absolute path, so the same file is the same source from any directory.
func fileURI(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
}

// runOutline prints a namespace's outline as an editable file, or replaces
// the outline with an edited one. The CLI is the human channel, so it may
// change chapters a tool call may not.
func runOutline(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const usage = "usage: memors-mcp outline show [--ns <name>] | outline apply <file|-> [--ns <name>] [--dry-run]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("outline", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace (default: the one named in the file, else \"default\")")
	dryRun := fs.Bool("dry-run", false, "with apply: check the file and print what would change, store nothing")
	positional, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "show":
		if len(positional) != 0 {
			return errors.New(usage)
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		name := firstNonEmpty(*ns, "default")
		o, err := store.ReadOutline(ctx, name)
		if err != nil {
			return err
		}
		cands, err := store.OutlineCandidates(ctx, name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, kb.RenderOutline(o, cands))
		return err
	case "apply":
		if len(positional) != 1 {
			return errors.New(usage)
		}
		var raw []byte
		if positional[0] == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(positional[0])
		}
		if err != nil {
			return err
		}
		fileNS, chapters, err := kb.ParseOutline(string(raw))
		if err != nil {
			return err
		}
		if *ns != "" && fileNS != "" && *ns != fileNS {
			return fmt.Errorf("the file is the outline of %q, not of %q", fileNS, *ns)
		}
		name := firstNonEmpty(*ns, fileNS, "default")
		// A dry run still opens for writing: the preview runs in a
		// transaction that is rolled back.
		store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		before, err := store.ReadOutline(ctx, name)
		if err != nil {
			return err
		}
		set := store.SetOutline
		if *dryRun {
			set = store.PreviewOutline
		}
		after, err := set(ctx, name, chapters, "cli", kb.ChannelCLI)
		if err != nil {
			return err
		}
		was, now := kb.RenderOutline(before, nil), kb.RenderOutline(after, nil)
		if was == now {
			fmt.Fprintln(stdout, "no change")
			return nil
		}
		fmt.Fprint(stdout, compact.Diff(was, now))
		members := 0
		for _, c := range after.Chapters {
			members += len(c.Members)
		}
		verb := "stored"
		if *dryRun {
			verb = "dry run, nothing stored"
		}
		fmt.Fprintf(stdout, "%s: %d chapters, %d members in %q\n", verb, len(after.Chapters), members, name)
		return nil
	}
	return errors.New(usage)
}

func runRead(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.SetOutput(stderr)
	history := fs.Bool("history", false, "print the revision or supersession chain instead of the text")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp read <memo://doc/...|memo://chunk/...|memo://source/...|memo://fact/...> [--history]")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	if *history {
		chain, err := store.History(ctx, positional[0])
		if err != nil {
			return err
		}
		for _, e := range chain {
			state := "history"
			if e.Live {
				state = "LIVE"
			}
			if e.Forgotten != "" {
				state = e.Forgotten
			}
			rev := ""
			if e.Revision > 0 {
				rev = fmt.Sprintf(" r%d", e.Revision)
			}
			if e.Version != "" {
				rev += " @" + e.Version
			}
			fmt.Fprintf(stdout, "%s%s  %-10s %s\n    %s\n", e.At.Format("2006-01-02"), rev, state, e.Summary, e.URI)
		}
		return nil
	}
	if kind, id, perr := kb.ParseURI(positional[0]); perr == nil && kind == "fact" {
		f, err := store.ReadFact(ctx, id)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(f)
	}
	text, prov, err := store.Read(ctx, positional[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "# %s\n", orUntitled(prov.Title))
	fmt.Fprintf(stdout, "namespace: %s  kind: %s  trust: %s  origin: %s  revision: %d\n", prov.Namespace, prov.Kind, prov.Trust, prov.Origin, prov.Revision)
	if prov.SourceURI != "" {
		fmt.Fprintf(stdout, "source: %s", prov.SourceURI)
		if prov.Version != "" {
			fmt.Fprintf(stdout, "  version: %s", prov.Version)
		}
		fmt.Fprintf(stdout, "  fetched: %s\n", prov.FetchedAt.Format("2006-01-02"))
	}
	fmt.Fprintln(stdout, strings.Repeat("-", 40))
	fmt.Fprintln(stdout, strings.TrimRight(text, "\n"))
	return nil
}

func runLs(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace filter")
	kind := fs.String("kind", "", "kind filter")
	since := fs.String("since", "", "only documents updated on/after this date (YYYY-MM-DD)")
	limit := fs.Int("limit", 50, "maximum rows")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	opts := kb.ListOptions{Namespace: *ns, Kind: *kind, Limit: *limit}
	if *since != "" {
		t, err := time.Parse("2006-01-02", *since)
		if err != nil {
			return fmt.Errorf("--since: %w", err)
		}
		opts.Since = t
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	entries, err := store.List(ctx, opts)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}
	if len(entries) == 0 {
		fmt.Fprintln(stdout, "(no documents)")
		return nil
	}
	for _, e := range entries {
		v := ""
		if e.Version != "" {
			v = " @" + e.Version
		}
		fmt.Fprintf(stdout, "%s  %-12s %-5s %-7s r%d %3d chunks  %s%s\n", e.UpdatedAt.Format("2006-01-02"), e.Namespace, e.Kind, e.Trust, e.Revision, e.Chunks, orUntitled(e.Title), v)
		fmt.Fprintf(stdout, "            %s\n", e.URI)
	}
	return nil
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repair := fs.Bool("repair", false, "queue missing vectors and rebuild broken indexes")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	rep, err := store.Verify(ctx, *repair)
	if err != nil {
		return err
	}
	if rep.Clean() {
		fmt.Fprintln(stdout, "ok: no problems found")
		return nil
	}
	for _, p := range rep.Problems {
		fmt.Fprintln(stdout, "problem:", p)
	}
	for _, r := range rep.Repaired {
		fmt.Fprintln(stdout, "repaired:", r)
	}
	if !*repair {
		fmt.Fprintln(stdout, "run `memors-mcp verify --repair` to fix what can be fixed")
	}
	return nil
}

func runExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	md := fs.String("md", "", "directory to write markdown files into")
	bundle := fs.String("bundle", "", "file to write one namespace into, with nothing lost (needs --ns)")
	ns := fs.String("ns", "", "only this namespace")
	index := fs.Bool("index", false, "print a compact index for AGENTS.md/CLAUDE.md instead of writing files")
	library := fs.String("library", "", "with --index: only this library, as name or name@version")
	maxBytes := fs.Int("max-bytes", 8192, "with --index: size cap")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if *md == "" && !*index && *bundle == "" {
		return errors.New("usage: memors-mcp export --md <dir> [--ns <name>] | export --bundle <file> --ns <name> | export --index [--ns <name>] [--library x@v] [--max-bytes 8192]")
	}
	if *bundle != "" && *ns == "" {
		return errors.New("export --bundle needs --ns <name>: a bundle holds one namespace (`memors-mcp ls` shows them)")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	if *index {
		opts := kb.IndexOptions{Namespace: *ns, MaxBytes: *maxBytes}
		opts.Library, opts.Version, _ = strings.Cut(*library, "@")
		text, err := store.ExportIndex(ctx, opts)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, text)
		return err
	}
	if *bundle != "" {
		return exportBundle(ctx, store, *bundle, *ns, stdout)
	}
	res, err := store.Export(ctx, *md, kb.ExportOptions{Namespace: *ns})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %d file(s) in %d namespace(s) to %s\n", res.Files, len(res.Namespaces), *md)
	return nil
}

// exportBundle writes the bundle to a temporary file next to path and
// renames it into place, so a failed export never leaves half a file.
func exportBundle(ctx context.Context, store *kb.Store, path, ns string, stdout io.Writer) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("cannot write the bundle next to %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	// CreateTemp makes the file 0600: the bundle holds everything the
	// namespace holds.
	st, err := store.ExportBundle(ctx, tmp, ns)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, kb.ErrNamespaceNotFound) {
		return fmt.Errorf("%w; `memors-mcp ls` shows the namespaces that hold documents", err)
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote namespace %q to %s (%s)\n", ns, path, bundleCounts(st))
	return nil
}

// bundleCounts sums up a bundle in a few words.
func bundleCounts(st *kb.BundleStats) string {
	return fmt.Sprintf("%d sources, %d documents, %d facts, %d entities, %d relations, %d pages, %d chapters",
		st.Count("sources"), st.Count("documents"), st.Count("facts"), st.Count("entities"), st.Count("edges"), st.Count("pages"), st.Count("outline_chapters"))
}

func runImport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	as := fs.String("as", "", "import under this namespace instead of the bundle's own")
	merge := fs.Bool("merge", false, "add what is missing to a namespace that exists; records already there are kept")
	embed := fs.Bool("embed", true, "embed now (false: queue the vectors for later)")
	keepTrust := fs.Bool("keep-trust", false, "keep the bundle's curated trust (only for a bundle you made yourself); without it curated records are stored as user")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp import <file> [--as <name> | --merge] [--keep-trust] [--embed=false]")
	}
	f, err := os.Open(positional[0])
	if err != nil {
		return fmt.Errorf("cannot read the bundle: %w", err)
	}
	defer f.Close()
	embedder, cleanup := loadEmbedder(ctx, *embed, stderr)
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	st, err := store.ImportBundle(ctx, f, kb.ImportOptions{As: *as, Merge: *merge, KeepTrust: *keepTrust, Actor: "cli", Channel: kb.ChannelCLI})
	switch {
	case errors.Is(err, kb.ErrNamespaceExists):
		return fmt.Errorf("%w; use --as <new-name> to import it beside the one there, or --merge to add what is missing", err)
	case errors.Is(err, kb.ErrBundleInvalid):
		return fmt.Errorf("%s is not a bundle this command can load (%w); make one with `memors-mcp export --bundle <file> --ns <name>`", positional[0], err)
	case err != nil && st == nil:
		return err
	}
	fmt.Fprintf(stdout, "imported namespace %q (%s)\n", st.Namespace, bundleCounts(st))
	if n := sumCounts(st.Skipped); n > 0 {
		fmt.Fprintf(stdout, "kept %d record(s) that were already there\n", n)
	}
	if st.Demoted > 0 {
		fmt.Fprintf(stdout, "%d record(s) the bundle marked curated were stored as user; for a bundle you made yourself, import with --keep-trust\n", st.Demoted)
	}
	if st.Outside > 0 {
		fmt.Fprintf(stdout, "left out %d link(s) to records the bundle does not hold\n", st.Outside)
	}
	if st.Remapped {
		fmt.Fprintln(stdout, "the records were already in this knowledge base, so the copies got new ids and their memo:// links were rewritten")
	}
	if err != nil {
		return fmt.Errorf("imported, but embedding failed: %w; run `memors-mcp backfill`", err)
	}
	if st.Pending > 0 {
		fmt.Fprintf(stdout, "%d passage(s) wait for vectors: search by meaning finds them after `memors-mcp backfill` (or the next serve)\n", st.Pending)
	}
	return nil
}

func sumCounts(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func runBackfill(ctx context.Context, stdout, stderr io.Writer) error {
	embedder, cleanup, err := buildEmbedder(ctx)
	if err != nil {
		return fmt.Errorf("backfill needs the embedding model: %w", err)
	}
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	n, err := store.Backfill(ctx)
	fmt.Fprintf(stdout, "embedded %d chunk(s)\n", n)
	return err
}

func printStatus(w io.Writer, st *kb.Status) {
	fmt.Fprintf(w, "Knowledge base: %s (%.2f MB, schema v%d)\n", st.Path, st.SizeMB, st.SchemaVersion)
	fmt.Fprintf(w, "Sources: %d   Live documents: %d (%d revisions)   Chunks: %d   Facts: %d\n", st.Sources, st.LiveDocuments, st.Revisions, st.Chunks, st.Facts)
	if st.DefaultModel == "" {
		fmt.Fprintln(w, "Embedding model: none yet (no vectors stored)")
	} else {
		fmt.Fprintf(w, "Embedding model: %s", st.DefaultModel)
		if p := st.PendingEmbeddings[st.DefaultModel]; p > 0 {
			fmt.Fprintf(w, "   pending vectors: %d (run `memors-mcp backfill`)", p)
		}
		fmt.Fprintln(w)
	}
	if st.JobsQueued+st.JobsFailed > 0 {
		fmt.Fprintf(w, "Jobs: %d queued, %d failed\n", st.JobsQueued, st.JobsFailed)
	}
	if !st.LastWrite.IsZero() {
		fmt.Fprintf(w, "Last write: %s\n", st.LastWrite.Format(time.RFC3339))
	}
	if len(st.Namespaces) > 0 {
		fmt.Fprintln(w, "Namespaces:")
		sort.Slice(st.Namespaces, func(i, j int) bool { return st.Namespaces[i].Name < st.Namespaces[j].Name })
		for _, n := range st.Namespaces {
			desc := ""
			if n.Description != "" {
				desc = "  — " + n.Description
			}
			fmt.Fprintf(w, "  %-16s %4d documents %5d chunks%s\n", n.Name, n.Documents, n.Chunks, desc)
		}
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstHeading(md string) string {
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "# ") {
			return strings.TrimSpace(t[2:])
		}
	}
	return ""
}

func orUntitled(t string) string {
	if t == "" {
		return "(untitled)"
	}
	return t
}

// parseInterspersed parses flags that may appear before or after positional
// arguments (`memors-mcp ingest file.md --ns grpc`), which the standard flag
// package does not do on its own. It returns the positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// fenceCode wraps a source file in a markdown code fence (language from the
// extension) so the chunker treats the whole file as one unsplittable block
// and the exact-identifier index sees it verbatim. Markdown files are left
// as they are.
func fenceCode(name, body string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	if ext == "md" || strings.HasPrefix(strings.TrimSpace(body), "```") {
		return body
	}
	return "```" + ext + "\n" + strings.TrimRight(body, "\n") + "\n```\n"
}

func runSearch(ctx context.Context, args []string, stdout, stderr io.Writer, explainCmd bool) error {
	name := "search"
	if explainCmd {
		name = "explain"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", retrieve.ModeAuto, "auto|hybrid|keyword|exact|semantic")
	ns := fs.String("ns", "", "namespace filter (comma-separated)")
	library := fs.String("library", "", "library filter")
	version := fs.String("version", "", "version filter")
	kind := fs.String("kind", "", "kind filter (comma-separated)")
	minTrust := fs.String("min-trust", "", "agent|user|curated")
	limit := fs.Int("limit", 10, "maximum results")
	granularity := fs.String("granularity", retrieve.GranularityChunk, "chunk|document")
	format := fs.String("format", "table", "table|json|md")
	explain := fs.Bool("explain", explainCmd, "include why each result ranked and the per-query trace")
	maxTokens := fs.Int("max-tokens", 8000, "response budget in estimated tokens")
	noEmbed := fs.Bool("no-model", false, "do not load the embedding model (keyword-only)")
	profileName := fs.String("profile", os.Getenv("MEMORS_PROFILE"), "ranking profile (see `memors-mcp profiles show`)")
	withRerank := fs.Bool("rerank", os.Getenv("MEMORS_RERANK") == "1", "attach the cross-encoder reranker (used by profiles with rerank on, e.g. precise)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) < 1 || len(positional) > 2 {
		return fmt.Errorf("usage: memors-mcp %s \"<query>\" [memo://uri] [flags]", name)
	}
	query := positional[0]
	var focus string
	if len(positional) == 2 {
		focus = positional[1]
	}
	cfg, err := ResolveConfig(os.Getenv)
	if err != nil {
		return err
	}
	embedder, cleanup := loadEmbedder(ctx, !*noEmbed, stderr)
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	profile, err := retrieve.Lookup(*profileName)
	if err != nil {
		return err
	}
	svc := retrieve.New(store, profile, cfg.LogQueries)
	if *withRerank {
		rr, closeRR, err := loadReranker(ctx, stderr)
		if err != nil {
			return err
		}
		defer closeRR()
		svc.WithReranker(rr)
	}
	rf := retrieve.FormatDetailed
	if *explain || focus != "" {
		rf = retrieve.FormatExplain
	}
	resp, err := svc.Search(ctx, retrieve.Request{Query: query, Mode: *mode, Granularity: *granularity, ResponseFormat: rf, MaxTokens: *maxTokens, Limit: *limit,
		Scope: retrieve.Scope{Namespaces: splitCSV(*ns), Kinds: splitCSV(*kind), Library: *library, Version: *version, MinTrust: *minTrust}})
	if err != nil {
		return err
	}
	if focus != "" {
		for _, r := range resp.Results {
			if r.URI == focus || r.ChunkURI == focus || r.DocumentURI == focus {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(r.Why)
			}
		}
		return fmt.Errorf("%s is not among the %d result(s) for this query", focus, len(resp.Results))
	}
	switch *format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(resp)
	case "md":
		fmt.Fprint(stdout, renderMarkdown(resp))
		return nil
	default:
		fmt.Fprint(stdout, renderTable(resp, *explain))
		return nil
	}
}

func renderTable(resp *retrieve.Response, explain bool) string {
	var sb strings.Builder
	if len(resp.Results) == 0 {
		fmt.Fprintf(&sb, "no results: %s\n", resp.Reason)
		if resp.Hint != "" {
			fmt.Fprintf(&sb, "hint: %s\n", resp.Hint)
		}
		if resp.Degraded {
			sb.WriteString("(degraded: no embedding model)\n")
		}
		return sb.String()
	}
	if resp.Degraded {
		sb.WriteString("(degraded: keyword-only, no embedding model)\n")
	}
	for _, r := range resp.Results {
		rel := "  kw  "
		if r.Relevance != nil {
			rel = fmt.Sprintf("%.2f %-8s", *r.Relevance, r.Band)
		}
		title := r.Title
		if r.SectionPath != "" {
			title += " > " + r.SectionPath
		}
		fmt.Fprintf(&sb, "%2d  %s  %-10s %-5s %s\n", r.Rank, rel, r.Provenance.Namespace, r.Provenance.Trust, title)
		fmt.Fprintf(&sb, "    %s", r.URI)
		if r.Provenance.Version != "" {
			fmt.Fprintf(&sb, "  @%s", r.Provenance.Version)
		}
		sb.WriteString("\n")
		fmt.Fprintf(&sb, "    %s\n", oneLine(r.Content, 110))
		if explain && r.Why != nil {
			fmt.Fprintf(&sb, "    why: fused %.5f × recency %.2f = %.5f", r.Why.Fused, r.Why.RecencyFactor, r.Why.Final)
			for _, a := range r.Why.Arms {
				fmt.Fprintf(&sb, " | %s #%d +%.5f", a.Arm, *a.Rank, a.Contribution)
				if len(a.MatchedTerms) > 0 {
					fmt.Fprintf(&sb, " (%s)", strings.Join(a.MatchedTerms, ","))
				}
			}
			sb.WriteString("\n")
		}
	}
	if resp.Trace != nil {
		t := resp.Trace
		fmt.Fprintf(&sb, "trace: %s (%s); scope %s; %d live docs, %d superseded/forgotten excluded; cutoff %s", t.ModeResolved, t.RoutingReason, t.Filtered.ByScope, t.Filtered.LiveDocs, t.Filtered.ByRevocation, t.Cutoff.Kind)
		for arm, ms := range t.LatencyMsPerArm {
			fmt.Fprintf(&sb, "; %s %.0fms", arm, ms)
		}
		if t.Budget.TruncatedCount > 0 {
			fmt.Fprintf(&sb, "; %d more left out by the budget", t.Budget.TruncatedCount)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func renderMarkdown(resp *retrieve.Response) string {
	var sb strings.Builder
	if len(resp.Results) == 0 {
		fmt.Fprintf(&sb, "_No results: %s._\n", resp.Reason)
		return sb.String()
	}
	sb.WriteString("| # | relevance | where | title | address |\n|---|---|---|---|---|\n")
	for _, r := range resp.Results {
		rel := "keyword"
		if r.Relevance != nil {
			rel = fmt.Sprintf("%.2f %s", *r.Relevance, r.Band)
		}
		fmt.Fprintf(&sb, "| %d | %s | %s/%s | %s | `%s` |\n", r.Rank, rel, r.Provenance.Namespace, r.Provenance.Kind, strings.ReplaceAll(r.Title, "|", "\\|"), r.URI)
	}
	return sb.String()
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func runLog(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: memors-mcp log tail [--n 20] | calls [--n 50] | show <id> | replay [--n 200] | prune")
	}
	sub, rest := args[0], args[1:]
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	switch sub {
	case "tail":
		fs := flag.NewFlagSet("log tail", flag.ContinueOnError)
		fs.SetOutput(stderr)
		n := fs.Int("n", 20, "rows")
		if _, err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		entries, err := store.QueryLogTail(ctx, *n)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			fmt.Fprintln(stdout, "(query log is empty; enable it with MEMORS_QUERY_LOG=1)")
			return nil
		}
		fmt.Fprintln(stdout, "searches:")
		for _, e := range entries {
			fmt.Fprintf(stdout, "%d  %s  %-22s %2d results %4dms  %s\n", e.ID, e.At.Format("2006-01-02 15:04:05"), e.Mode, e.NResults, e.LatencyMs, oneLine(loggedQueries(e.Args), 80))
		}
		calls, err := store.CallLogTail(ctx, *n)
		if err != nil {
			return err
		}
		if len(calls) > 0 {
			fmt.Fprintln(stdout, "tool calls:")
			printCalls(stdout, calls)
		}
		return nil
	case "calls":
		fs := flag.NewFlagSet("log calls", flag.ContinueOnError)
		fs.SetOutput(stderr)
		n := fs.Int("n", 50, "rows")
		if _, err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		calls, err := store.CallLogTail(ctx, *n)
		if err != nil {
			return err
		}
		if len(calls) == 0 {
			fmt.Fprintln(stdout, "(call log is empty; enable it with MEMORS_QUERY_LOG=1 on the server)")
			return nil
		}
		printCalls(stdout, calls)
		return nil
	case "show":
		if len(rest) != 1 {
			return errors.New("usage: memors-mcp log show <id>")
		}
		var id int64
		if _, err := fmt.Sscanf(rest[0], "%d", &id); err != nil {
			return fmt.Errorf("bad id %q", rest[0])
		}
		e, err := store.QueryLogEntry(ctx, id)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(e)
	case "replay":
		// Turns logged queries into unlabelled eval candidates: one JSON
		// object per line with the query, scope, and the addresses that
		// came back, ready to be labelled and pasted into a corpus file.
		fs := flag.NewFlagSet("log replay", flag.ContinueOnError)
		fs.SetOutput(stderr)
		n := fs.Int("n", 200, "rows")
		if _, err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		entries, err := store.QueryLogTail(ctx, *n)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		for _, e := range entries {
			var args map[string]any
			_ = json.Unmarshal([]byte(e.Args), &args)
			var top []string
			_ = json.Unmarshal(e.TopURIs, &top)
			cand := map[string]any{"id": fmt.Sprintf("log-%d", e.ID), "query": loggedQueries(e.Args), "scope": args["scope"], "mode": e.Mode, "returned": top, "relevant": []string{}, "irrelevant": []string{}, "category": "unlabelled"}
			if err := enc.Encode(cand); err != nil {
				return err
			}
		}
		return nil
	case "prune":
		n, err := store.QueryLogPrune(ctx, 10000, 30*24*time.Hour)
		if err != nil {
			return err
		}
		c, err := store.CallLogPrune(ctx, 10000, 30*24*time.Hour)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "pruned %d search row(s) and %d call row(s)\n", n, c)
		return nil
	default:
		return fmt.Errorf("unknown log subcommand %q", sub)
	}
}

// loggedQueries pulls the query strings out of a logged args_json.
func loggedQueries(args string) string {
	var v struct {
		Queries []string `json:"queries"`
	}
	if err := json.Unmarshal([]byte(args), &v); err != nil || len(v.Queries) == 0 {
		return args
	}
	return strings.Join(v.Queries, " | ")
}

func runModelLs(ctx context.Context, stdout, stderr io.Writer) error {
	installed := map[string]kb.InstalledModel{}
	if store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil); err == nil {
		rows, err := store.InstalledModels(ctx)
		closeFn()
		if err != nil {
			return err
		}
		for _, m := range rows {
			installed[m.ID] = m
		}
	}
	selected, _ := selectedModel()
	fmt.Fprintf(stdout, "%-18s %-5s %-20s %-10s %s\n", "id", "dim", "licence", "vectors", "note")
	for _, m := range embedding.Known {
		marks := ""
		if m.ID == selected.ID {
			marks += "*"
		}
		if im, ok := installed[m.ID]; ok {
			if im.IsDefault {
				marks += " (kb default)"
			}
			fmt.Fprintf(stdout, "%-18s %-5d %-20s %-10d %s%s\n", m.ID, m.Dim, m.Licence, im.Vectors, m.Note, marks)
		} else {
			fmt.Fprintf(stdout, "%-18s %-5d %-20s %-10s %s%s\n", m.ID, m.Dim, m.Licence, "-", m.Note, marks)
		}
	}
	fmt.Fprintln(stdout, "\n* = selected by MEMORS_MODEL (or the registry default). `model smoke --all` tests which models load.")
	return nil
}

// runModelSmoke downloads and loads candidate models, embeds three
// sentences and checks sim(a,a') > sim(a,b), and times a ~256-token input.
// It is spike S4 as a command, so the bake-off can repeat it anywhere.
func runModelSmoke(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var ids []string
	all := false
	for _, a := range args {
		if a == "--all" {
			all = true
		} else {
			ids = append(ids, a)
		}
	}
	if all {
		ids = nil
		for _, m := range embedding.Known {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return errors.New("usage: memors-mcp model smoke <id>... | --all")
	}
	fmt.Fprintln(stdout, "| model | loads | sane | dim | p50 ms (1 × ~256 tok) | p50 ms (batch 16) | note |")
	fmt.Fprintln(stdout, "|---|---|---|---|---|---|---|")
	for _, id := range ids {
		info, err := embedding.LookupModel(id)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, embedding.Smoke(ctx, info, embedding.DefaultModelDir()))
	}
	return nil
}

func runReindex(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("reindex", flag.ContinueOnError)
	fs.SetOutput(stderr)
	model := fs.String("model", "", "model id (default: MEMORS_MODEL or minilm)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if *model != "" {
		if err := os.Setenv("MEMORS_MODEL", *model); err != nil {
			return err
		}
	}
	embedder, cleanup, err := buildEmbedder(ctx)
	if err != nil {
		return fmt.Errorf("reindex needs the embedding model: %w", err)
	}
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	last := -1
	n, err := store.Reindex(ctx, func(done, total int) {
		pct := done * 100 / max(total, 1)
		if pct/10 != last/10 {
			slog.Info("reindex progress", "model", embedder.Info().ID, "done", done, "total", total, "pct", pct)
			last = pct
		}
	})
	fmt.Fprintf(stdout, "embedded %d chunk(s) with %s\n", n, embedder.Info().ID)
	return err
}

func runProfiles(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "show" {
		return errors.New("usage: memors-mcp profiles show [<name>]")
	}
	if len(args) == 2 {
		p, err := retrieve.Lookup(args[1])
		if err != nil {
			return err
		}
		fmt.Fprint(stdout, retrieve.Describe(p))
		return nil
	}
	for _, p := range retrieve.Profiles() {
		fmt.Fprint(stdout, retrieve.Describe(p))
		fmt.Fprintln(stdout)
	}
	return nil
}

// runEval is the lab instrument: it loads the fixture corpora into a fresh
// temporary knowledge base with the chosen embedding model(s), runs the
// labelled queries under the chosen profile(s), and prints quality next to
// cost. It never touches the configured knowledge base.
func runEval(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	models := fs.String("models", "hash", "comma-separated model ids (hash = the deterministic test embedder; others download)")
	profilesFlag := fs.String("profiles", "default", "comma-separated profile names, or 'all'")
	corpus := fs.String("corpus", "all", "notes|kb|all")
	format := fs.String("format", "table", "table|md|json")
	explainFailures := fs.Bool("explain-failures", false, "print why each missed query was missed")
	agentProxy := fs.Bool("agent-proxy", false, "add the two-round agent proxy strategy")
	withRerank := fs.Bool("rerank", false, "attach the cross-encoder reranker so the precise profile can use it")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	var reranker rerank.Reranker
	if *withRerank {
		rr, closeRR, err := loadReranker(ctx, stderr)
		if err != nil {
			return err
		}
		defer closeRR()
		reranker = rr
	}
	profileNames := splitCSV(*profilesFlag)
	if *profilesFlag == "all" {
		profileNames = nil
		for _, p := range retrieve.Profiles() {
			profileNames = append(profileNames, p.Name)
		}
	}
	type run struct {
		model, profile string
		notes, kbRep   *eval.Report
	}
	var runs []run
	for _, modelID := range splitCSV(*models) {
		var emb embedding.Embedder
		cleanup := func() {}
		if modelID == "hash" {
			emb = embedding.NewHashEmbedder(384)
		} else {
			info, err := embedding.LookupModel(modelID)
			if err != nil {
				return err
			}
			e, c, err := embedding.Load(ctx, info, embedding.DefaultModelDir())
			if err != nil {
				return fmt.Errorf("model %s: %w", modelID, err)
			}
			emb, cleanup = e, c
		}
		dir, err := os.MkdirTemp("", "memors-eval-")
		if err != nil {
			cleanup()
			return err
		}
		db, err := kb.Open(ctx, dir, "eval", kb.Options{})
		if err != nil {
			cleanup()
			return err
		}
		store := kb.NewStore(db, emb)
		t0 := time.Now()
		var notesIDs, kbIDs map[string]string
		var loadStats *eval.LoadStats
		if *corpus != "kb" {
			if notesIDs, _, err = eval.Load(ctx, store, eval.ToDocs(eval.Corpus())); err != nil {
				db.Close()
				cleanup()
				return err
			}
		}
		if *corpus != "notes" {
			if kbIDs, loadStats, err = eval.Load(ctx, store, eval.CorpusKB()); err != nil {
				db.Close()
				cleanup()
				return err
			}
		}
		slog.Info("loaded eval corpora", "model", modelID, "seconds", fmt.Sprintf("%.1f", time.Since(t0).Seconds()))
		for _, pname := range profileNames {
			p, err := retrieve.Lookup(pname)
			if err != nil {
				db.Close()
				cleanup()
				return err
			}
			svc := retrieve.New(store, p, false)
			if reranker != nil {
				svc.WithReranker(reranker)
			}
			r := run{model: modelID, profile: pname}
			opts := eval.RunOptions{RealModel: modelID != "hash"}
			if notesIDs != nil {
				if r.notes, err = eval.Run(ctx, svc, notesIDs, eval.Queries(), opts); err != nil {
					db.Close()
					cleanup()
					return err
				}
				r.notes.Strategy, r.notes.Model = pname, modelID
			}
			if kbIDs != nil {
				if r.kbRep, err = eval.Run(ctx, svc, kbIDs, eval.QueriesKB(), opts); err != nil {
					db.Close()
					cleanup()
					return err
				}
				r.kbRep.Strategy, r.kbRep.Model = pname, modelID
				if loadStats != nil {
					r.kbRep.Cost.WritePerDocMs, r.kbRep.Cost.Docs, r.kbRep.Cost.Chunks = loadStats.PerDocMs, loadStats.Docs, loadStats.Chunks
				}
			}
			runs = append(runs, r)
		}
		if *agentProxy && kbIDs != nil {
			r, err := eval.Run(ctx, retrieve.New(store, retrieve.Default, false), kbIDs, eval.QueriesKB(), eval.RunOptions{AgentProxy: true, RealModel: modelID != "hash"})
			if err == nil {
				r.Strategy, r.Model = "agent-proxy", modelID
				runs = append(runs, run{model: modelID, profile: "agent-proxy", kbRep: r})
			}
		}
		db.Close()
		cleanup()
		os.RemoveAll(dir)
	}

	switch *format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(runs)
	default:
		var notes, kbs []*eval.Report
		for _, r := range runs {
			if r.notes != nil {
				r.notes.Strategy = r.model + "/" + r.profile
				notes = append(notes, r.notes)
			}
			if r.kbRep != nil {
				r.kbRep.Strategy = r.model + "/" + r.profile
				kbs = append(kbs, r.kbRep)
			}
		}
		if len(notes) > 0 {
			fmt.Fprint(stdout, eval.CompareMarkdown("notes corpus (79 docs, 29 queries)", notes))
			fmt.Fprintln(stdout)
		}
		if len(kbs) > 0 {
			fmt.Fprint(stdout, eval.CompareMarkdown("knowledge-base corpus (314 docs, 19 queries)", kbs))
			fmt.Fprintln(stdout)
		}
		if *format == "md" && len(runs) == 1 {
			if runs[0].notes != nil {
				fmt.Fprint(stdout, runs[0].notes.Markdown("notes corpus: per query"))
			}
			if runs[0].kbRep != nil {
				fmt.Fprint(stdout, runs[0].kbRep.Markdown("knowledge-base corpus: per query"))
			}
		}
		if *explainFailures {
			for _, r := range runs {
				for _, rep := range []*eval.Report{r.notes, r.kbRep} {
					if rep == nil {
						continue
					}
					for _, q := range rep.PerQuery {
						if q.Skipped || q.Abstained != nil || q.MRR == 1 {
							continue
						}
						fmt.Fprintf(stdout, "miss  %s/%s  %s (%s): R@1 %.2f MRR %.2f nDCG %.2f; first relevant hit via %s\n", r.model, r.profile, q.QueryID, q.Category, q.RecallAt1, q.MRR, q.NDCG10, strings.Join(q.FirstHitArms, "+"))
					}
				}
			}
		}
		return nil
	}
}

// loadReranker loads the registry's default cross-encoder (MEMORS_RERANKER
// names another id).
func loadReranker(ctx context.Context, stderr io.Writer) (rerank.Reranker, func(), error) {
	id := os.Getenv("MEMORS_RERANKER")
	if id == "" {
		id = "ms-marco-minilm"
	}
	info, err := rerank.Lookup(id)
	if err != nil {
		return nil, nil, err
	}
	ce, err := rerank.Load(ctx, info, embedding.DefaultModelDir())
	if err != nil {
		return nil, nil, fmt.Errorf("reranker: %w", err)
	}
	slog.Info("reranker loaded", "model", id)
	return ce, ce.Close, nil
}

// --- facts, forgetting, trust (P4) ---

func runRemember(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "default", "namespace")
	about := fs.String("about", "", "comma-separated names the fact is about")
	validFrom := fs.String("valid-from", "", "YYYY-MM-DD when it became true")
	validTo := fs.String("valid-to", "", "YYYY-MM-DD when it stopped being true")
	supersedes := fs.String("supersedes", "", "memo://fact/<id> this fact replaces")
	evidence := fs.String("evidence", "", "memo://chunk/<n> that supports it")
	trust := fs.String("trust", kb.TrustUser, "user|curated")
	origin := fs.String("origin", kb.OriginUserSaid, "web|user-said|agent-derived")
	noEmbed := fs.Bool("no-model", false, "do not load the embedding model")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp remember \"<statement>\" [flags]")
	}
	if *trust != kb.TrustUser && *trust != kb.TrustCurated {
		return errors.New("--trust must be user or curated")
	}
	vf, err := parseCLIDate(*validFrom)
	if err != nil {
		return fmt.Errorf("--valid-from: %w", err)
	}
	vt, err := parseCLIDate(*validTo)
	if err != nil {
		return fmt.Errorf("--valid-to: %w", err)
	}
	embedder, cleanup := loadEmbedder(ctx, !*noEmbed, stderr)
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	f, err := store.Remember(ctx, kb.RememberInput{Namespace: *ns, Statement: positional[0], About: splitCSV(*about), ValidFrom: vf, ValidTo: vt, Supersedes: *supersedes, EvidenceURI: *evidence, Origin: *origin, Trust: *trust, Actor: "cli", Channel: kb.ChannelCLI})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "recorded %s (trust %s)", f.URI, f.Trust)
	if *supersedes != "" {
		fmt.Fprintf(stdout, "; %s is now history", *supersedes)
	}
	fmt.Fprintln(stdout)
	return nil
}

func runForget(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	fs.SetOutput(stderr)
	reason := fs.String("reason", "", "why (required; shown to anyone who reads the address later)")
	redact := fs.Bool("redact", false, "also erase the stored text")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 || *reason == "" {
		return errors.New("usage: memors-mcp forget <memo://doc/...|memo://fact/...> --reason \"<why>\" [--redact]")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := store.Forget(ctx, kb.ForgetInput{URI: positional[0], Reason: *reason, Redact: *redact, Actor: "cli", Channel: kb.ChannelCLI}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "forgot %s: %s\n", positional[0], *reason)
	return nil
}

func runFacts(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "ls" {
		return errors.New("usage: memors-mcp facts ls [--ns <name>] [--trust agent|user|curated] [--as-of YYYY-MM-DD] [--history] [--limit n] [--offset n] [--evidence] [--json]")
	}
	fs := flag.NewFlagSet("facts ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace")
	asOf := fs.String("as-of", "", "what was believed on this date")
	history := fs.Bool("history", false, "include replaced facts")
	trust := fs.String("trust", "", "only facts at this trust: agent, user or curated")
	limit := fs.Int("limit", 100, "how many facts to list, newest first")
	offset := fs.Int("offset", 0, "skip this many facts (paging)")
	evidence := fs.Bool("evidence", false, "with --json: add the passage each fact gives as evidence")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args[1:]); err != nil {
		return err
	}
	switch *trust {
	case "", kb.TrustAgent, kb.TrustUser, kb.TrustCurated:
	default:
		return fmt.Errorf("--trust must be agent, user or curated, not %q", *trust)
	}
	t, err := parseCLIDate(*asOf)
	if err != nil {
		return fmt.Errorf("--as-of: %w", err)
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	facts, err := store.ListFacts(ctx, kb.FactFilter{Namespace: *ns, AsOf: t, IncludeHistory: *history, Trust: *trust, Limit: *limit, Offset: *offset})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if !*evidence {
			return enc.Encode(facts)
		}
		out := make([]factOut, 0, len(facts))
		for _, f := range facts {
			out = append(out, factOut{Fact: f, Evidence: passageOf(ctx, store, f.EvidenceChunkID)})
		}
		return enc.Encode(out)
	}
	if len(facts) == 0 {
		fmt.Fprintln(stdout, "(no facts)")
		return nil
	}
	for _, f := range facts {
		state := "live"
		if f.InvalidatedAt != nil {
			state = "replaced " + f.InvalidatedAt.Format("2006-01-02")
		}
		window := ""
		if f.ValidFrom != nil || f.ValidTo != nil {
			window = " valid " + dateOr(f.ValidFrom, "…") + "→" + dateOr(f.ValidTo, "…")
		}
		fmt.Fprintf(stdout, "%s  %-10s %-7s %-22s %s%s\n", f.RecordedAt.Format("2006-01-02"), f.Namespace, f.Trust, state, f.Statement, window)
		fmt.Fprintf(stdout, "            %s", f.URI)
		if f.EvidenceURI != "" {
			fmt.Fprintf(stdout, "  evidence %s", f.EvidenceURI)
		}
		fmt.Fprintln(stdout)
	}
	return nil
}

func runTrust(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: memors-mcp trust ls | promote <uri>... --to user|curated [--if-trust <trust>] [--json] | demote <uri>... --to agent|user")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "ls":
		store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		rows, err := store.TrustSummary(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%-10s %-10s %s\n", "trust", "documents", "facts")
		for _, r := range rows {
			fmt.Fprintf(stdout, "%-10s %-10d %d\n", r.Trust, r.Documents, r.Facts)
		}
		return nil
	case "promote", "demote":
		fs := flag.NewFlagSet("trust "+sub, flag.ContinueOnError)
		fs.SetOutput(stderr)
		to := fs.String("to", "", "target trust")
		ifTrust := fs.String("if-trust", "", "only change records that are at this trust now; others are left alone")
		asJSON := fs.Bool("json", false, "print one result per address as JSON")
		positional, err := parseInterspersed(fs, rest)
		if err != nil {
			return err
		}
		if len(positional) == 0 || *to == "" {
			return fmt.Errorf("usage: memors-mcp trust %s <uri>... --to <trust> [--if-trust <trust>] [--json]", sub)
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		// Each address is its own change: one that fails does not stop the
		// others, and the command fails at the end if any did.
		results := make([]trustResult, 0, len(positional))
		failed := 0
		for _, uri := range positional {
			r := trustResult{URI: uri, To: *to}
			from, err := store.TrustOf(ctx, uri)
			r.From = from
			switch {
			case err != nil:
			case *ifTrust != "" && from != *ifTrust:
				r.Skipped = fmt.Sprintf("trust is %s, not %s", from, *ifTrust)
			default:
				if err = store.SetTrust(ctx, uri, *to, "cli", kb.ChannelCLI); err == nil {
					r.Applied = true
				}
			}
			if err != nil {
				r.Error = err.Error()
				failed++
			}
			results = append(results, r)
			if *asJSON {
				continue
			}
			switch {
			case r.Error != "":
				fmt.Fprintf(stderr, "%s: %s\n", uri, r.Error)
			case r.Skipped != "":
				fmt.Fprintf(stdout, "%s: left alone (%s)\n", uri, r.Skipped)
			default:
				fmt.Fprintf(stdout, "%s: trust is now %s (audited, channel cli)\n", uri, *to)
			}
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(results); err != nil {
				return err
			}
		}
		if failed == 1 && len(positional) == 1 {
			return errors.New(results[0].Error)
		}
		if failed > 0 {
			return fmt.Errorf("%d of %d addresses failed", failed, len(positional))
		}
		return nil
	default:
		return fmt.Errorf("unknown trust subcommand %q", sub)
	}
}

// trustResult is one address's outcome in `trust promote --json`.
type trustResult struct {
	URI     string `json:"uri"`
	From    string `json:"from,omitempty"`
	To      string `json:"to"`
	Applied bool   `json:"applied"`
	Skipped string `json:"skipped,omitempty"` // why --if-trust left it alone
	Error   string `json:"error,omitempty"`
}

// passageOut is a passage shown next to what cites it.
type passageOut struct {
	URI      string `json:"uri"`
	Document string `json:"document"` // memo://doc/<id>
	Title    string `json:"title"`
	Section  string `json:"section,omitempty"`
	Text     string `json:"text"`
}

// factOut is a fact with the passage it gives as evidence.
type factOut struct {
	kb.Fact
	Evidence *passageOut `json:"evidence,omitempty"`
}

// passageOf reads a fact's evidence passage; nil when it has none or the
// passage is gone.
func passageOf(ctx context.Context, store *kb.Store, chunkID *int64) *passageOut {
	if chunkID == nil {
		return nil
	}
	c, err := store.ReadChunk(ctx, *chunkID)
	if err != nil {
		return nil
	}
	return &passageOut{URI: c.URI, Document: c.DocumentURI, Title: c.Prov.Title, Section: c.SectionPath, Text: c.Text}
}

// tidyNamespace is what is left to tidy in one namespace.
type tidyNamespace struct {
	Namespace string         `json:"namespace"`
	Open      map[string]int `json:"open"`     // open work items by kind, as last scanned
	Findings  map[string]int `json:"findings"` // lint findings by kind
	Facts     map[string]int `json:"facts"`    // live facts by trust
}

// runTidy summarises, per namespace, what there is to tidy: open work
// items, lint findings and facts by trust. It changes nothing; the work
// items are those the last `compact` scan left.
func runTidy(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tidy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace (default: all)")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	namespaces := []string{*ns}
	if *ns == "" {
		if namespaces, err = store.Namespaces(ctx); err != nil {
			return err
		}
	}
	out := []tidyNamespace{}
	for _, n := range namespaces {
		row := tidyNamespace{Namespace: n, Open: map[string]int{}, Findings: map[string]int{}}
		items, err := store.ListWorkItems(ctx, n, "", "open", 0)
		if err != nil {
			return err
		}
		for _, w := range items {
			if w.Kind != compact.KindQuestion {
				row.Open[w.Kind]++
			}
		}
		findings, err := compact.Lint(ctx, store, n, time.Now())
		if err != nil {
			return err
		}
		for _, f := range findings {
			row.Findings[f.Kind]++
		}
		if row.Facts, err = store.FactTrustCounts(ctx, n); err != nil {
			return err
		}
		out = append(out, row)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"namespaces": out})
	}
	if len(out) == 0 {
		fmt.Fprintln(stdout, "(no namespaces)")
		return nil
	}
	for _, row := range out {
		fmt.Fprintf(stdout, "%s\n  open items: %s\n  lint:       %s\n  facts:      %s\n", row.Namespace, countsLine(row.Open), countsLine(row.Findings), countsLine(row.Facts))
	}
	return nil
}

// countsLine prints a count per name, names in order.
func countsLine(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%d %s", m[k], k))
	}
	return strings.Join(parts, ", ")
}

func parseCLIDate(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("%q is not YYYY-MM-DD or RFC3339", s)
}

func dateOr(t *time.Time, def string) string {
	if t == nil {
		return def
	}
	return t.Format("2006-01-02")
}

// runExplore walks the graph index from one entity (P7).
func runExplore(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("explore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "resolve the name in this namespace only")
	hops := fs.Int("hops", 1, "1: entities sharing a passage; 2: their neighbours too")
	asOf := fs.String("as-of", "", "YYYY-MM-DD: only passages current on that date")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp explore <name|memo://entity/id> [--ns <name>] [--hops 1|2] [--as-of YYYY-MM-DD] [--json]")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	name := positional[0]
	if kind, id, err := kb.ParseURI(name); err == nil && kind == "entity" {
		name = id
	}
	var at *time.Time
	if *asOf != "" {
		t, err := time.Parse("2006-01-02", *asOf)
		if err != nil {
			return fmt.Errorf("--as-of: %w", err)
		}
		at = &t
	}
	ex, err := store.Explore(ctx, name, *ns, *hops, at)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(ex)
	}
	fmt.Fprintf(stdout, "%s  (%s, %s, %d passage(s))  %s\n", ex.Entity.Canonical, ex.Entity.Namespace, ex.Entity.Type, ex.Entity.Mentions, ex.Entity.URI)
	if len(ex.Entity.Aliases) > 0 {
		fmt.Fprintf(stdout, "also known as: %s\n", strings.Join(ex.Entity.Aliases, ", "))
	}
	for _, c := range ex.Chunks {
		fmt.Fprintf(stdout, "  %s\n", c)
	}
	if len(ex.Neighbours) == 0 {
		fmt.Fprintln(stdout, "(no neighbours)")
	}
	for _, n := range ex.Neighbours {
		rel := ""
		if n.Rel != "" {
			rel = "  [" + n.Rel + "]"
		}
		fmt.Fprintf(stdout, "hop %d  %-30s %2d shared%s  evidence: %s\n", n.Hop, n.Entity.Canonical, n.Shared, rel, strings.Join(n.Evidence, " "))
	}
	return nil
}

// runGraph is the human side of entity resolution: the review queue of
// near-duplicate names, and the decision to merge or keep apart.
func runGraph(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: memors-mcp graph merges [--state open|merged|rejected] | merge <id> | reject <id> | rebuild [--ns <name>]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "merges":
		fs := flag.NewFlagSet("graph merges", flag.ContinueOnError)
		fs.SetOutput(stderr)
		state := fs.String("state", "open", "open|merged|rejected|all")
		if _, err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		if *state == "all" {
			*state = ""
		}
		list, err := store.MergeCandidates(ctx, *state)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(stdout, "(no merge candidates)")
			return nil
		}
		for _, m := range list {
			fmt.Fprintf(stdout, "%4d  %.2f  %-9s %q <> %q  (%s; %s)\n", m.ID, m.Score, m.State, m.A.Canonical, m.B.Canonical, m.A.Namespace, m.Reason)
		}
		fmt.Fprintln(stdout, "decide with: memors-mcp graph merge <id> | reject <id>")
		return nil
	case "rebuild":
		fs := flag.NewFlagSet("graph rebuild", flag.ContinueOnError)
		fs.SetOutput(stderr)
		ns := fs.String("ns", "", "namespace (default: all)")
		if _, err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		n, err := store.RebuildMentions(ctx, *ns)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "re-extracted mentions for %d passage(s)\n", n)
		return nil
	case "merge", "reject":
		if len(rest) != 1 {
			return fmt.Errorf("usage: memors-mcp graph %s <id>", sub)
		}
		var id int64
		if _, err := fmt.Sscanf(rest[0], "%d", &id); err != nil {
			return fmt.Errorf("bad id %q", rest[0])
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		if err := store.DecideMerge(ctx, id, sub == "merge", "cli", kb.ChannelCLI); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "candidate %d %sd\n", id, sub)
		return nil
	default:
		return fmt.Errorf("unknown graph subcommand %q", sub)
	}
}

// runCompact proposes compaction work; with --executor it also does the page,
// chapter and overview items through a model (ollama, openai for any server
// that speaks the OpenAI API, claude or claude-foundry) and submits them (dry
// run unless --apply). The server never writes a page; this command is the client.
func runCompact(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("compact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace (default: all)")
	kinds := fs.String("kinds", "", "comma-separated: page,stale,conflict,merge,duplicate,outline,topic,overview (default: all)")
	lint := fs.Bool("lint", false, "also print lint findings")
	asJSON := fs.Bool("json", false, "print JSON")
	noScan := fs.Bool("no-scan", false, "list the open items as they are, without scanning for new ones (changes nothing)")
	evidence := fs.Bool("evidence", false, "with --json: add the passages that back the facts of conflict items")
	executor := fs.String("executor", "", "write page, chapter and overview items with a model: ollama (MEMORS_OLLAMA_URL, MEMORS_OLLAMA_MODEL) openai, any OpenAI-compatible server (MEMORS_OPENAI_URL, MEMORS_OPENAI_MODEL, MEMORS_OPENAI_API_KEY), claude, the Claude API (ANTHROPIC_API_KEY, MEMORS_CLAUDE_MODEL), or claude-foundry, Claude on Microsoft Foundry (ANTHROPIC_FOUNDRY_API_KEY, ANTHROPIC_FOUNDRY_RESOURCE, MEMORS_CLAUDE_MODEL)")
	model := fs.String("model", "", "with --executor: the model to write with (on claude-foundry the deployment name); overrides MEMORS_OLLAMA_MODEL, MEMORS_OPENAI_MODEL or MEMORS_CLAUDE_MODEL")
	apply := fs.Bool("apply", false, "with --executor: submit the pages instead of a dry run, then go on to the chapters and the overview they unlock")
	allowRemote := fs.Bool("allow-remote", false, "with --executor ollama or openai: allow a non-loopback MEMORS_OLLAMA_URL or MEMORS_OPENAI_URL (the claude executors are always remote and do not need it)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if *model != "" && *executor == "" {
		return errors.New("--model needs --executor: it names the model the executor writes with")
	}
	if *noScan && *executor != "" {
		return errors.New("--no-scan only lists: it cannot be combined with --executor")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: *noScan, NoCreate: *noScan}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	kindList := splitCSV(*kinds)
	wanted := map[string]bool{}
	for _, k := range kindList {
		wanted[k] = true
	}
	namespaces := []string{*ns}
	if *ns == "" {
		if namespaces, err = store.Namespaces(ctx); err != nil {
			return err
		}
	}
	var items []kb.WorkItem
	var findings []compact.Finding
	scan := func() error {
		items = nil
		for _, n := range namespaces {
			if !*noScan {
				if _, err := compact.Generate(ctx, store, n, kindList); err != nil {
					return err
				}
			}
			list, err := store.ListWorkItems(ctx, n, "", "open", 0)
			if err != nil {
				return err
			}
			for _, w := range list {
				// Questions have their own listing (memors-mcp questions).
				if w.Kind != compact.KindQuestion && (len(wanted) == 0 || wanted[w.Kind]) {
					items = append(items, w)
				}
			}
		}
		return nil
	}
	if err := scan(); err != nil {
		return err
	}
	if *lint {
		for _, n := range namespaces {
			f, err := compact.Lint(ctx, store, n, time.Now())
			if err != nil {
				return err
			}
			findings = append(findings, f...)
		}
	}
	if *executor != "" {
		// --model wins over the executor's environment variable.
		modelOr := func(env string) string {
			if *model != "" {
				return *model
			}
			return os.Getenv(env)
		}
		var ex compact.Executor
		var err error
		switch *executor {
		case "ollama":
			ex, err = compact.NewOllama(os.Getenv("MEMORS_OLLAMA_URL"), modelOr("MEMORS_OLLAMA_MODEL"), *allowRemote)
		case "openai":
			ex, err = compact.NewOpenAI(os.Getenv("MEMORS_OPENAI_URL"), modelOr("MEMORS_OPENAI_MODEL"), os.Getenv("MEMORS_OPENAI_API_KEY"), *allowRemote)
		case "claude":
			ex = compact.NewClaude(modelOr("MEMORS_CLAUDE_MODEL"))
		case "claude-foundry":
			ex, err = compact.NewClaudeFoundry(modelOr("MEMORS_CLAUDE_MODEL"), os.Getenv("ANTHROPIC_FOUNDRY_API_KEY"), os.Getenv("ANTHROPIC_FOUNDRY_RESOURCE"), os.Getenv("ANTHROPIC_FOUNDRY_BASE_URL"))
		default:
			err = fmt.Errorf("unknown executor %q (ollama, openai, claude or claude-foundry)", *executor)
		}
		if err != nil {
			return err
		}
		// Written pages unlock chapters, and chapters the overview: with
		// --apply the scan is repeated for those, each item tried once.
		// Outline items are left to a person or to the calling agent.
		tried := map[string]bool{}
		for pass := 0; pass < 3; pass++ {
			did := false
			for _, w := range items {
				if tried[w.ID] {
					continue
				}
				var res compact.Result
				var err error
				switch w.Kind {
				case compact.KindPage, compact.KindStale:
					var p compact.PagePayload
					if err := json.Unmarshal(w.Payload, &p); err != nil {
						return err
					}
					fmt.Fprintf(stdout, "%s writing page for %s …\n", *executor, p.Entity.Canonical)
					res, err = ex.WritePage(ctx, p)
				case compact.KindTopic:
					var p compact.TopicPayload
					if err := json.Unmarshal(w.Payload, &p); err != nil {
						return err
					}
					fmt.Fprintf(stdout, "%s writing chapter %s …\n", *executor, p.Chapter.Title)
					res, err = ex.WriteTopic(ctx, p)
				case compact.KindOverview:
					var p compact.OverviewPayload
					if err := json.Unmarshal(w.Payload, &p); err != nil {
						return err
					}
					fmt.Fprintf(stdout, "%s writing the overview of %s …\n", *executor, p.Namespace)
					res, err = ex.WriteOverview(ctx, p)
				default:
					continue
				}
				tried[w.ID], did = true, true
				if err != nil {
					slog.Error("work item failed", "item", w.ID, "err", err)
					continue
				}
				rep, err := compact.Submit(ctx, store, w.ID, res, !*apply, ex.Name(), kb.ChannelWorker)
				if err != nil {
					slog.Error("submit failed", "item", w.ID, "err", err)
					continue
				}
				printReport(stdout, rep)
			}
			if !*apply || !did {
				break
			}
			if err := scan(); err != nil {
				return err
			}
		}
		return nil
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		out := map[string]any{"items": items, "findings": findings}
		if *evidence {
			passages := map[string]passageOut{}
			for _, w := range items {
				if w.Kind != compact.KindConflict {
					continue
				}
				var p compact.ConflictPayload
				if err := json.Unmarshal(w.Payload, &p); err != nil {
					continue
				}
				for _, f := range []kb.Fact{p.A, p.B} {
					if ev := passageOf(ctx, store, f.EvidenceChunkID); ev != nil {
						passages[f.EvidenceURI] = *ev
					}
				}
			}
			out["evidence"] = passages
		}
		return enc.Encode(out)
	}
	if len(items) == 0 {
		fmt.Fprintln(stdout, "no open work items")
	}
	for _, w := range items {
		fmt.Fprintf(stdout, "%s  %-9s %s\n", w.ID, w.Kind, oneLine(string(w.Payload), 100))
	}
	for _, f := range findings {
		fmt.Fprintf(stdout, "lint %-13s %s  %s\n", f.Kind, f.URI, f.Message)
	}
	if len(items) > 0 {
		fmt.Fprintln(stdout, "next: memors-mcp submit <id> --content-file page.md [--dry-run] | --outline-file outline.md | --keep <memo://fact/..> | --accept|--reject | --skip")
	}
	return nil
}

func printReport(w io.Writer, rep *compact.Report) {
	state := "applied"
	if rep.DryRun {
		state = "dry run"
	} else if !rep.Applied {
		state = "not applied"
	}
	fmt.Fprintf(w, "%s %s item %s", state, rep.Kind, rep.ItemID)
	if rep.PageURI != "" {
		fmt.Fprintf(w, "  page %s", rep.PageURI)
	}
	if len(rep.Answers) > 0 {
		fmt.Fprintf(w, "  answer %s", strings.Join(rep.Answers, ", "))
	}
	fmt.Fprintln(w)
	if rep.Note != "" {
		fmt.Fprintln(w, "  "+rep.Note)
	}
	for _, s := range rep.Warnings {
		fmt.Fprintln(w, "  warning: "+s)
	}
	for _, s := range rep.Omitted {
		fmt.Fprintln(w, "  omitted: "+s)
	}
	for _, s := range rep.Unsupported {
		fmt.Fprintln(w, "  unsupported: "+s)
	}
	for _, s := range rep.Misquoted {
		fmt.Fprintln(w, "  misquoted: "+strings.ReplaceAll(s, "\n", " ⏎ "))
	}
	if rep.Diff != "" {
		fmt.Fprint(w, rep.Diff)
	}
}

// runSubmit is the human (or script) side of a work item.
func runSubmit(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	contentFile := fs.String("content-file", "", "page, chapter and overview items: markdown file with the page (- for stdin)")
	title := fs.String("title", "", "page, chapter and overview items: title")
	outlineFile := fs.String("outline-file", "", "outline items: the outline, in the form `outline show` prints")
	keep := fs.String("keep", "", "conflict items: memo://fact/<id> to keep")
	accept := fs.Bool("accept", false, "merge items: merge the names")
	reject := fs.Bool("reject", false, "merge items: keep the names apart")
	reason := fs.String("reason", "", "why (audited)")
	answer := fs.String("answer", "", "question items: comma-separated memo:// addresses that now hold the answer")
	skip := fs.Bool("skip", false, "close the item without doing anything")
	dry := fs.Bool("dry-run", false, "show the diff and checks without writing")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp submit <item-id> [--content-file f.md --title t | --outline-file o.md | --keep <memo://fact/..> | --accept | --reject | --answer <memo://..>[,..] | --skip] [--reason ..] [--dry-run] [--json]")
	}
	res := compact.Result{Title: *title, Keep: *keep, Reason: *reason, Answer: splitCSV(*answer), Skip: *skip}
	if *contentFile != "" {
		var b []byte
		if *contentFile == "-" {
			b, err = io.ReadAll(os.Stdin)
		} else {
			b, err = os.ReadFile(*contentFile)
		}
		if err != nil {
			return err
		}
		res.Content = string(b)
	}
	if *outlineFile != "" {
		b, err := os.ReadFile(*outlineFile)
		if err != nil {
			return err
		}
		_, chapters, err := kb.ParseOutline(string(b))
		if err != nil {
			return err
		}
		for _, c := range chapters {
			in := compact.OutlineChapterIn{ID: c.ID, Title: c.Title, Scope: c.Scope, Members: []string{}}
			for _, m := range c.Members {
				in.Members = append(in.Members, m.URI())
			}
			res.Outline = append(res.Outline, in)
		}
	}
	if *accept || *reject {
		v := *accept
		res.Accept = &v
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	rep, err := compact.Submit(ctx, store, positional[0], res, *dry, "cli", kb.ChannelCLI)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	printReport(stdout, rep)
	return nil
}

// runLint prints what a librarian would flag, changing nothing.
func runLint(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace (default: all)")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	namespaces := []string{*ns}
	if *ns == "" {
		if namespaces, err = store.Namespaces(ctx); err != nil {
			return err
		}
	}
	var all []compact.Finding
	for _, n := range namespaces {
		f, err := compact.Lint(ctx, store, n, time.Now())
		if err != nil {
			return err
		}
		all = append(all, f...)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(all)
	}
	if len(all) == 0 {
		fmt.Fprintln(stdout, "clean: no contradictions, orphans, missing or stale pages, or expired facts")
		return nil
	}
	for _, f := range all {
		fmt.Fprintf(stdout, "%-13s %s  %s\n", f.Kind, f.URI, f.Message)
	}
	return nil
}

// runPages lists curated pages.
func runPages(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "ls" {
		return errors.New("usage: memors-mcp pages ls [--ns <name>] [--stale] [--json]")
	}
	fs := flag.NewFlagSet("pages ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace")
	stale := fs.Bool("stale", false, "only stale pages")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, args[1:]); err != nil {
		return err
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	pages, err := store.ListPages(ctx, kb.PageFilter{Namespace: *ns, StaleOnly: *stale})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(pages)
	}
	if len(pages) == 0 {
		fmt.Fprintln(stdout, "(no pages; agents write them through compact/submit)")
		return nil
	}
	for _, p := range pages {
		flag := ""
		if p.Stale {
			flag = "  STALE: " + p.StaleReason
		}
		fmt.Fprintf(stdout, "%s  %-10s %-8s rev %d  %d source(s)  %s  %s%s\n", p.BuiltAt.Format("2006-01-02"), p.Namespace, p.Kind, p.BuiltFromRev, len(p.Sources), p.Title, p.URI, flag)
	}
	return nil
}

// runUI serves the read-only web face on loopback and prints the URL.
func runUI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:0", "listen address (loopback unless --allow-remote)")
	allowRemote := fs.Bool("allow-remote", false, "allow a non-loopback address (the UI shows everything in the knowledge base)")
	noModel := fs.Bool("no-model", false, "do not load the embedding model (search is keyword-only)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	cfg, err := ResolveConfig(os.Getenv)
	if err != nil {
		return err
	}
	if err := retrieve.LoadOverrides(filepath.Join(filepath.Dir(cfg.KBDir), "profiles.json")); err != nil {
		return err
	}
	embedder, cleanup := loadEmbedder(ctx, !*noModel, stderr)
	defer cleanup()
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, embedder)
	if err != nil {
		return err
	}
	defer closeFn()
	profile, err := retrieve.Lookup(os.Getenv("MEMORS_PROFILE"))
	if err != nil {
		return err
	}
	svc := retrieve.New(store, profile, false)
	obs.Default().AddCollector(store.MetricsCollector(5 * time.Second))
	srv := ui.New(store, svc, serverVersion)
	srv.SetEval(func(ctx context.Context) (string, error) {
		return evalReportMarkdown(ctx)
	})
	ln, err := srv.Listen(*addr, *allowRemote)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "memors-mcp ui: http://%s  (read-only; Ctrl-C to stop)\n", ln.Addr())
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdown)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// evalReportMarkdown runs the labelled corpora with the hash embedder in a
// throwaway knowledge base (the CI gate) and returns the markdown report.
func evalReportMarkdown(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "memors-eval-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	db, err := kb.Open(ctx, dir, "eval", kb.Options{})
	if err != nil {
		return "", err
	}
	defer db.Close()
	store := kb.NewStore(db, embedding.NewHashEmbedder(384))
	notes, _, err := eval.Load(ctx, store, eval.ToDocs(eval.Corpus()))
	if err != nil {
		return "", err
	}
	kbIDs, _, err := eval.Load(ctx, store, eval.CorpusKB())
	if err != nil {
		return "", err
	}
	factIDs, err := eval.LoadFacts(ctx, store, kbIDs, eval.FactsKB(), eval.ForgottenDocsKB())
	if err != nil {
		return "", err
	}
	for k, v := range factIDs {
		kbIDs[k] = v
	}
	svc := retrieve.New(store, retrieve.Default, false)
	a, err := eval.Run(ctx, svc, notes, eval.Queries(), eval.RunOptions{})
	if err != nil {
		return "", err
	}
	b, err := eval.Run(ctx, svc, kbIDs, append(eval.QueriesKB(), eval.QueriesFactsKB()...), eval.RunOptions{})
	if err != nil {
		return "", err
	}
	return a.Markdown("notes corpus") + "\n" + b.Markdown("knowledge-base corpus"), nil
}

// runMigrate brings the file to this binary's schema version and exits.
func runMigrate(ctx context.Context, stdout, stderr io.Writer) error {
	store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	st, err := store.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is at schema v%d\n", st.Path, st.SchemaVersion)
	return nil
}

func printCalls(w io.Writer, calls []kb.CallLogEntry) {
	for _, c := range calls {
		state := "ok"
		if !c.OK {
			state = "ERR " + c.ErrorClass
		}
		fmt.Fprintf(w, "%d  %s  %-12s %-9s %4dms %3d results %5d tok  %s  %s\n", c.ID, c.At.Format("2006-01-02 15:04:05"), c.Client, c.Tool, c.LatencyMs, c.NResults, c.TokensOut, state, oneLine(string(c.Args), 70))
	}
}

// isExportTOC says whether name is the README.md or SUMMARY.md of an export
// written by `export --md` (a book.toml sits beside it): a table of contents,
// not a document to ingest.
func isExportTOC(p, name string) bool {
	if name != "README.md" && name != "SUMMARY.md" {
		return false
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(p), "book.toml"))
	return err == nil
}
