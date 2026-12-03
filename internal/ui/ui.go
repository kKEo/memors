// Package ui is the optional read-only web face of a knowledge base
// (roadmap P9): server-rendered HTML over the same store and the same
// retrieve.Service the MCP server and the CLI use, so every number a human
// sees here is the number the agent saw. GET only; loopback only unless
// told otherwise; the Host header is checked against the bound address so a
// page on another origin cannot reach it through DNS rebinding.
package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kKEo/memors/internal/compact"
	"github.com/kKEo/memors/internal/kb"
	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/internal/obs"
	"github.com/kKEo/memors/internal/retrieve"
)

//go:embed templates/*.html
var templateFS embed.FS

// Server serves the read-only UI.
type Server struct {
	store   *kb.Store
	search  *retrieve.Service
	version string
	tmpl    *template.Template
	hosts   map[string]bool // allowed Host header values
	mu      sync.Mutex
	evalFn  func(ctx context.Context) (string, error)
	evalOut string

	live     live.Source // nil unless hosted by `serve --http`
	registry *obs.Registry
}

// New builds the handler set. hosts are the Host header values accepted
// (the listen address and its loopback spellings).
func New(store *kb.Store, search *retrieve.Service, version string, opts ...Option) *Server {
	funcs := template.FuncMap{
		"f3":   func(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) },
		"f5":   func(v float64) string { return strconv.FormatFloat(v, 'f', 5, 64) },
		"pf":   func(v *float64) string { return ptrF(v, 3) },
		"pi":   func(v *int) string { return ptrI(v) },
		"date": func(t time.Time) string { return t.UTC().Format("2006-01-02") },
		"dt":   func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") },
		"pdt": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.UTC().Format("2006-01-02 15:04:05")
		},
		"pdate": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.UTC().Format("2006-01-02")
		},
		"join": strings.Join,
		"list": func(v ...string) []string { return v },
		"href": uriHref,
		"md":   renderMarkdown,
		"json": func(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) },
		"ms":   func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) },
		"f1":   func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) },
		"dur":  fmtDuration,
		"qms": func(v float64) string {
			if math.IsNaN(v) {
				return "—"
			}
			return strconv.FormatFloat(v, 'f', 1, 64)
		},
		"bytes": fmtBytes,
		// The Live page's plain words.
		"ago":        ago,
		"spell":      spell,
		"took":       took,
		"plural":     plural,
		"clientName": clientName,
		"toolDid":    toolDid,
		"toolDoing":  toolDoing,
		"comma":      comma,
		"mb": func(v float64) string {
			if v < 0.1 {
				return "under 0.1 MB"
			}
			return strconv.FormatFloat(v, 'f', 1, 64) + " MB"
		},
		// entry pairs a book entry with what a contents line needs around
		// it: the namespace for the link and the page being read.
		"entry": func(ns, current string, e any) any {
			var entry kb.BookEntry
			switch v := e.(type) {
			case kb.BookEntry:
				entry = v
			case *kb.BookEntry:
				entry = *v
			}
			return struct {
				NS, Current string
				Entry       kb.BookEntry
			}{ns, current, entry}
		},
		"short": func(s string) string {
			if len(s) > 12 {
				return s[:8]
			}
			return s
		},
	}
	t := template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html"))
	s := &Server{store: store, search: search, version: version, tmpl: t, hosts: map[string]bool{}, registry: obs.Default()}
	for _, o := range opts {
		o(s)
	}
	return s
}

// SetEval installs the function that produces the eval report (the CLI
// wires it so the ui package does not depend on the eval package).
func (s *Server) SetEval(fn func(ctx context.Context) (string, error)) { s.evalFn = fn }

// AllowHost adds an accepted Host header value.
func (s *Server) AllowHost(h string) { s.hosts[strings.ToLower(h)] = true }

// Listen binds addr (loopback unless allowRemote) and returns the listener,
// having registered its address as an allowed host.
func (s *Server) Listen(addr string, allowRemote bool) (net.Listener, error) {
	ln, err := Listen(addr, allowRemote)
	if err != nil {
		return nil, err
	}
	s.AllowListener(ln)
	return ln, nil
}

// Listen binds addr, refusing a non-loopback address unless allowRemote.
func Listen(addr string, allowRemote bool) (net.Listener, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("address must be host:port: %w", err)
	}
	if !allowRemote && host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, fmt.Errorf("refusing to listen on %s: the UI is read-only but shows everything in the knowledge base; pass --allow-remote if that is intended", addr)
	}
	return net.Listen("tcp", addr)
}

// AllowListener accepts the Host header values that reach ln: its bound
// address and the loopback spellings of its port.
func (s *Server) AllowListener(ln net.Listener) {
	for _, h := range ListenerHosts(ln) {
		s.AllowHost(h)
	}
}

// ListenerHosts lists the Host header values that reach ln: its bound
// address and the loopback spellings of its port. Other loopback servers
// (the scenario studio) use the same list for their Host check.
func ListenerHosts(ln net.Listener) []string {
	bound := ln.Addr().String()
	_, port, _ := net.SplitHostPort(bound)
	return []string{bound, "localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port}
}

// Handler returns the http.Handler: GET only, Host checked, no mutation.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /search", s.searchPage)
	mux.HandleFunc("GET /doc/{id}", s.docPage)
	mux.HandleFunc("GET /chunk/{id}", s.chunkPage)
	mux.HandleFunc("GET /source/{id}", s.sourcePage)
	mux.HandleFunc("GET /facts", s.factsPage)
	mux.HandleFunc("GET /fact/{id}", s.factPage)
	mux.HandleFunc("GET /entity/{id}", s.entityPage)
	mux.HandleFunc("GET /page/{id}", s.pagePage)
	mux.HandleFunc("GET /pages", s.pagesPage)
	mux.HandleFunc("GET /book", s.bookIndex)
	mux.HandleFunc("GET /book/{ns}", s.bookContents)
	mux.HandleFunc("GET /book/{ns}/{id}", s.bookRead)
	mux.HandleFunc("GET /status", s.statusPage)
	mux.HandleFunc("GET /log", s.logPage)
	mux.HandleFunc("GET /ingest", s.ingestPage)
	mux.HandleFunc("GET /ingest/{id}", s.ingestRunPage)
	mux.HandleFunc("GET /lint", s.lintPage)
	mux.HandleFunc("GET /eval", s.evalPage)
	if s.live != nil {
		mux.HandleFunc("GET /live", s.livePage)
		mux.HandleFunc("GET /live.json", s.liveJSON)
	}
	mux.HandleFunc("GET /style.css", s.css)
	mux.Handle("GET /metrics", obs.Handler(obs.Default()))
	return s.guard(mux)
}

// guard rejects non-GET methods and unknown Host headers.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "read-only: the UI has no mutating routes; use the CLI or the MCP tools", http.StatusMethodNotAllowed)
			return
		}
		if len(s.hosts) > 0 && !s.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "unexpected Host header (DNS rebinding defence); open the UI by the address memors-mcp printed", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		t := obs.Start()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		route := r.Pattern
		if route == "" {
			route = "other"
		}
		uiRequests.With(route, strconv.Itoa(sw.status)).Inc()
		uiSeconds.With(route).Observe(t.Seconds())
	})
}

type page struct {
	Title   string
	Version string
	Query   string
	Data    any
	Error   string
	Refresh int    // seconds; >0 makes the page reload itself (no JS, CSP-safe)
	Live    bool   // hosted by a live server: nav shows Live
	Uptime  string // live only
}

func (s *Server) render(w http.ResponseWriter, name, title string, data any) {
	s.renderPage(w, name, page{Title: title, Version: s.version, Data: data})
}

func (s *Server) renderPage(w http.ResponseWriter, name string, p page) {
	p.Version = s.version
	if s.live != nil {
		p.Live = true
		p.Uptime = fmtDuration(time.Since(s.live.Live().Started).Round(time.Second))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, p); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var forgotten *kb.Forgotten
	switch {
	case errors.Is(err, kb.ErrNotFound):
		code = http.StatusNotFound
	case errors.As(err, &forgotten):
		code = http.StatusGone
	}
	w.WriteHeader(code)
	s.render(w, "error.html", "Error", err.Error())
}

func (s *Server) css(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(styleCSS))
}

// --- pages ---

type homeData struct {
	Status *kb.Status
	Recent []kb.ListEntry
	Pages  []kb.Page
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	recent, _ := s.store.List(r.Context(), kb.ListOptions{Limit: 15})
	pages, _ := s.store.ListPages(r.Context(), kb.PageFilter{Limit: 10})
	s.render(w, "home.html", "memors-mcp", homeData{Status: st, Recent: recent, Pages: pages})
}

// SearchData is what the search page renders: the same Response the CLI
// and MCP get, with explain on.
type SearchData struct {
	Query       string
	Mode        string
	Granularity string
	Namespace   string
	Library     string
	Version     string
	AsOf        string
	Resp        *retrieve.Response
	Err         string
}

// Search runs the query exactly as the agent would (explain format), so the
// equality test can compare numbers.
func (s *Server) Search(ctx context.Context, q, mode, gran, ns, library, version, asOf string) (*retrieve.Response, error) {
	req := retrieve.Request{Query: q, Mode: mode, Granularity: gran, ResponseFormat: retrieve.FormatExplain, Limit: 10, MaxTokens: 1 << 20}
	if ns != "" {
		req.Scope.Namespaces = []string{ns}
	}
	req.Scope.Library, req.Scope.Version = library, version
	if asOf != "" {
		t, err := time.Parse("2006-01-02", asOf)
		if err != nil {
			return nil, fmt.Errorf("as_of: %w", err)
		}
		req.AsOf = &t
	}
	if req.Mode == "" {
		req.Mode = retrieve.ModeAuto
	}
	if req.Granularity == "" {
		req.Granularity = retrieve.GranularityDocument
	}
	return s.search.Search(ctx, req)
}

func (s *Server) searchPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := SearchData{Query: strings.TrimSpace(q.Get("q")), Mode: q.Get("mode"), Granularity: q.Get("granularity"), Namespace: q.Get("ns"), Library: q.Get("library"), Version: q.Get("version"), AsOf: q.Get("as_of")}
	if d.Query != "" {
		resp, err := s.Search(r.Context(), d.Query, d.Mode, d.Granularity, d.Namespace, d.Library, d.Version, d.AsOf)
		if err != nil {
			d.Err = err.Error()
		} else {
			d.Resp = resp
		}
	}
	s.render(w, "search.html", "Search", d)
}

type docData struct {
	Doc     *kb.Document
	Chunks  []kb.ChunkRead
	History []kb.HistoryEntry
}

func (s *Server) docPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, err := s.store.ReadDocument(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	history, _ := s.store.History(r.Context(), d.URI)
	chunks, _ := s.docChunks(r.Context(), id)
	s.render(w, "doc.html", d.Prov.Title, docData{Doc: d, Chunks: chunks, History: history})
}

func (s *Server) docChunks(ctx context.Context, docID string) ([]kb.ChunkRead, error) {
	rows, err := s.store.DB().QueryContext(ctx, `SELECT id FROM chunks WHERE document_id = ? ORDER BY ord`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []kb.ChunkRead
	for _, id := range ids {
		c, err := s.store.ReadChunk(ctx, id)
		if err == nil {
			out = append(out, *c)
		}
	}
	return out, nil
}

type chunkData struct {
	Chunk    *kb.ChunkRead
	Prev     string
	Next     string
	Entities []kb.Entity
	Pages    []kb.Page
}

func (s *Server) chunkPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, fmt.Errorf("chunk id: %w", kb.ErrNotFound))
		return
	}
	c, err := s.store.ReadChunk(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	prev, next, _ := s.store.Neighbours(r.Context(), c)
	ents, _ := s.chunkEntities(r.Context(), id)
	s.render(w, "chunk.html", fmt.Sprintf("Passage %d", id), chunkData{Chunk: c, Prev: prev, Next: next, Entities: ents})
}

func (s *Server) chunkEntities(ctx context.Context, chunkID int64) ([]kb.Entity, error) {
	rows, err := s.store.DB().QueryContext(ctx, `SELECT e.id, e.namespace, e.canonical, e.type FROM mentions m JOIN entities e ON e.id = m.entity_id WHERE m.chunk_id = ? ORDER BY m.weight DESC, e.canonical`, chunkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kb.Entity
	for rows.Next() {
		var e kb.Entity
		if err := rows.Scan(&e.ID, &e.Namespace, &e.Canonical, &e.Type); err != nil {
			return nil, err
		}
		e.URI = "memo://entity/" + e.ID
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Server) sourcePage(w http.ResponseWriter, r *http.Request) {
	text, prov, err := s.store.Read(r.Context(), "memo://source/"+r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	history, _ := s.store.History(r.Context(), "memo://source/"+r.PathValue("id"))
	s.render(w, "source.html", prov.Title, struct {
		Prov    kb.Provenance
		Text    string
		History []kb.HistoryEntry
		ID      string
	}{prov, text, history, r.PathValue("id")})
}

type factsData struct {
	Namespace string
	AsOf      string
	History   bool
	Facts     []kb.Fact
}

func (s *Server) factsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := factsData{Namespace: q.Get("ns"), AsOf: q.Get("as_of"), History: q.Get("history") == "1"}
	f := kb.FactFilter{Namespace: d.Namespace, IncludeHistory: d.History, Limit: 500}
	if d.AsOf != "" {
		t, err := time.Parse("2006-01-02", d.AsOf)
		if err != nil {
			s.fail(w, err)
			return
		}
		f.AsOf = &t
	}
	facts, err := s.store.ListFacts(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	d.Facts = facts
	s.render(w, "facts.html", "Facts", d)
}

func (s *Server) factPage(w http.ResponseWriter, r *http.Request) {
	f, err := s.store.ReadFact(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	history, _ := s.store.History(r.Context(), f.URI)
	var evidence *kb.ChunkRead
	if f.EvidenceChunkID != nil {
		evidence, _ = s.store.ReadChunk(r.Context(), *f.EvidenceChunkID)
	}
	s.render(w, "fact.html", "Fact", struct {
		Fact     *kb.Fact
		Evidence *kb.ChunkRead
		History  []kb.HistoryEntry
	}{f, evidence, history})
}

func (s *Server) entityPage(w http.ResponseWriter, r *http.Request) {
	hops := 1
	if r.URL.Query().Get("hops") == "2" {
		hops = 2
	}
	ex, err := s.store.Explore(r.Context(), r.PathValue("id"), r.URL.Query().Get("ns"), hops, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	facts, _ := s.store.FactsAbout(r.Context(), ex.Entity.ID)
	var pg *kb.Page
	pages, _ := s.store.ListPages(r.Context(), kb.PageFilter{Namespace: ex.Entity.Namespace, Kind: kb.PageKindEntity})
	for i := range pages {
		if pages[i].SubjectID == ex.Entity.ID {
			pg = &pages[i]
		}
	}
	s.render(w, "entity.html", ex.Entity.Canonical, struct {
		Ex    *kb.Exploration
		Hops  int
		Facts []kb.Fact
		Page  *kb.Page
	}{ex, hops, facts, pg})
}

func (s *Server) pagePage(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.ReadPage(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "page.html", p.Title, p)
}

// bookData is what the book templates read: the book and the page being
// read, or the namespaces to choose from.
type bookData struct {
	Namespaces []string
	Book       *kb.Book
	Current    string // id of the page being read
	Page       *kb.Page
	Prev, Next *kb.BookEntry
}

// bookIndex lists the namespaces that have an outline, and goes straight to
// the book when there is one.
func (s *Server) bookIndex(w http.ResponseWriter, r *http.Request) {
	namespaces, err := s.store.OutlinedNamespaces(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(namespaces) == 1 {
		http.Redirect(w, r, "/book/"+url.PathEscape(namespaces[0]), http.StatusFound)
		return
	}
	s.render(w, "book.html", "Book", bookData{Namespaces: namespaces})
}

func (s *Server) book(w http.ResponseWriter, r *http.Request) *kb.Book {
	ns := r.PathValue("ns")
	b, err := s.store.Book(r.Context(), ns)
	if err == nil && len(b.Chapters) == 0 {
		err = fmt.Errorf("namespace %q has no outline, so no book: %w", ns, kb.ErrNotFound)
	}
	if err != nil {
		s.fail(w, err)
		return nil
	}
	return b
}

// bookContents is a namespace's table of contents.
func (s *Server) bookContents(w http.ResponseWriter, r *http.Request) {
	if b := s.book(w, r); b != nil {
		s.render(w, "book.html", b.Namespace+" · Book", bookData{Book: b})
	}
}

// bookRead shows one page of the book with the contents beside it and the
// pages before and after it in reading order.
func (s *Server) bookRead(w http.ResponseWriter, r *http.Request) {
	b := s.book(w, r)
	if b == nil {
		return
	}
	p, err := s.store.ReadPage(r.Context(), r.PathValue("id"))
	if err == nil && p.Namespace != b.Namespace {
		err = fmt.Errorf("%s is not a page of %q: %w", p.URI, b.Namespace, kb.ErrNotFound)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	d := bookData{Book: b, Current: p.ID, Page: p}
	order := b.Order()
	for i := range order {
		if order[i].PageID != p.ID {
			continue
		}
		if i > 0 {
			d.Prev = &order[i-1]
		}
		if i+1 < len(order) {
			d.Next = &order[i+1]
		}
	}
	s.render(w, "book_page.html", p.Title, d)
}

func (s *Server) pagesPage(w http.ResponseWriter, r *http.Request) {
	pages, err := s.store.ListPages(r.Context(), kb.PageFilter{Namespace: r.URL.Query().Get("ns"), StaleOnly: r.URL.Query().Get("stale") == "1"})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "pages.html", "Pages", pages)
}

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.Status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	models, _ := s.store.InstalledModels(r.Context())
	profiles := retrieve.Profiles()
	ingests, _ := s.store.IngestRunsTail(r.Context(), 5)
	s.render(w, "status.html", "Status", struct {
		Status   *kb.Status
		Models   []kb.InstalledModel
		Ingests  []kb.IngestRun
		Profiles []retrieve.Profile
		Describe func(retrieve.Profile) string
	}{st, models, ingests, profiles, retrieve.Describe})
}

func (s *Server) logPage(w http.ResponseWriter, r *http.Request) {
	entries, err := s.store.QueryLogTail(r.Context(), 100)
	if err != nil {
		s.fail(w, err)
		return
	}
	type row struct {
		kb.QueryLogEntry
		Queries string
	}
	rows := make([]row, 0, len(entries))
	for _, e := range entries {
		var v struct {
			Queries []string `json:"queries"`
		}
		_ = json.Unmarshal([]byte(e.Args), &v)
		rows = append(rows, row{e, strings.Join(v.Queries, " | ")})
	}
	calls, _ := s.store.CallLogTail(r.Context(), 100)
	s.render(w, "log.html", "Query log", struct {
		Searches []row
		Calls    []kb.CallLogEntry
	}{rows, calls})
}

// ingestRefresh is how often the ingest console reloads while a run is live.
const ingestRefresh = 2

// refreshFor returns the reload interval, every seconds: on while live,
// unless ?refresh=off.
func refreshFor(r *http.Request, live bool, every int) int {
	if !live || r.URL.Query().Get("refresh") == "off" {
		return 0
	}
	return every
}

func (s *Server) ingestPage(w http.ResponseWriter, r *http.Request) {
	runs, err := s.store.IngestRunsTail(r.Context(), 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	sum, err := s.store.IngestSummary(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var inFlight []live.Call
	if s.live != nil {
		for _, c := range s.live.Live().InFlight {
			if c.Tool == "ingest" {
				inFlight = append(inFlight, c)
			}
		}
	}
	s.renderPage(w, "ingest.html", page{Title: "Ingest", Refresh: refreshFor(r, sum.Running > 0 || len(inFlight) > 0, ingestRefresh),
		Data: struct {
			Summary  kb.IngestSummary
			Runs     []kb.IngestRun
			InFlight []live.Call
			Now      time.Time
		}{sum, runs, inFlight, time.Now()}})
}

func (s *Server) ingestRunPage(w http.ResponseWriter, r *http.Request) {
	run, items, err := s.store.IngestRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderPage(w, "ingest_run.html", page{Title: "Ingest run", Refresh: refreshFor(r, run.State == kb.RunRunning, ingestRefresh),
		Data: struct {
			Run   kb.IngestRun
			Items []kb.IngestItem
		}{run, items}})
}

func (s *Server) lintPage(w http.ResponseWriter, r *http.Request) {
	namespaces := []string{r.URL.Query().Get("ns")}
	if namespaces[0] == "" {
		ns, err := s.store.Namespaces(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		namespaces = ns
	}
	var all []compact.Finding
	for _, ns := range namespaces {
		f, err := compact.Lint(r.Context(), s.store, ns, time.Now())
		if err != nil {
			s.fail(w, err)
			return
		}
		all = append(all, f...)
	}
	items, _ := s.store.ListWorkItems(r.Context(), r.URL.Query().Get("ns"), "", "open", 100)
	s.render(w, "lint.html", "Lint", struct {
		Findings []compact.Finding
		Items    []kb.WorkItem
	}{all, items})
}

func (s *Server) evalPage(w http.ResponseWriter, r *http.Request) {
	if s.evalFn == nil {
		s.render(w, "eval.html", "Eval", "The eval report is not wired in this build.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.evalOut == "" {
		out, err := s.evalFn(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		s.evalOut = out
	}
	s.render(w, "eval.html", "Eval", s.evalOut)
}

// --- helpers ---

func ptrF(v *float64, prec int) string {
	if v == nil {
		return "–"
	}
	return strconv.FormatFloat(*v, 'f', prec, 64)
}

func ptrI(v *int) string {
	if v == nil {
		return "–"
	}
	return strconv.Itoa(*v)
}

// uriHref maps a memo:// address to a UI path.
func uriHref(uri string) string {
	kind, id, err := kb.ParseURI(uri)
	if err != nil {
		return "/"
	}
	switch kind {
	case "doc", "chunk", "source", "fact", "entity", "page":
		return "/" + kind + "/" + id
	}
	return "/"
}

func fmtDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	case d < time.Minute:
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
	default:
		return d.Round(time.Second).String()
	}
}

// comma groups a count's digits in threes: 5,210.
func comma(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func fmtBytes(n int64) string {
	switch {
	case n < 1<<10:
		return strconv.FormatInt(n, 10) + " B"
	case n < 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', 1, 64) + " KB"
	default:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	}
}

const styleCSS = `
:root { --fg:#1b1b1b; --muted:#5f6165; --line:#ddd; --bg:#fff; --accent:#1a5fb4; --warn:#a3480f; --soft:#f6f6f4; --ok:#1a7a3a; --on-accent:#fff; color-scheme:light dark; }
@media (prefers-color-scheme:dark) { :root { --fg:#e9e9e6; --muted:#a3a5a8; --line:#3a3b3f; --bg:#1b1c1f; --accent:#7fb2f0; --warn:#eba169; --soft:#26272b; --ok:#63c486; --on-accent:#10131a; } }
* { box-sizing:border-box; }
body { font:15px/1.45 system-ui, -apple-system, "Segoe UI", sans-serif; color:var(--fg); background:var(--bg); margin:0; }
header { border-bottom:1px solid var(--line); padding:.6rem 1rem; display:flex; gap:1rem; align-items:center; flex-wrap:wrap; }
header a { color:var(--fg); text-decoration:none; } header a:hover { text-decoration:underline; }
header .brand { font-weight:700; } header .version { color:var(--muted); font-size:.85em; }
header form { margin-left:auto; display:flex; gap:.4rem; }
main { max-width:1100px; margin:0 auto; padding:1rem; }
h1 { font-size:1.4rem; margin:.4rem 0 .8rem; } h2 { font-size:1.1rem; margin:1.2rem 0 .5rem; }
table { border-collapse:collapse; width:100%; font-size:.93em; } th, td { text-align:left; padding:.35rem .5rem; border-bottom:1px solid var(--line); vertical-align:top; }
th { color:var(--muted); font-weight:600; } td.num, th.num { text-align:right; font-variant-numeric:tabular-nums; }
pre { background:var(--soft); padding:.8rem; overflow:auto; white-space:pre-wrap; border-radius:4px; }
code { background:var(--soft); padding:0 .25em; border-radius:3px; font-size:.92em; }
.muted { color:var(--muted); } .warn { color:var(--warn); } .ok { color:var(--ok); }
.badge { display:inline-block; padding:0 .45em; border:1px solid var(--line); border-radius:999px; font-size:.8em; color:var(--muted); }
.badge.strong { border-color:var(--ok); color:var(--ok); } .badge.moderate { border-color:var(--accent); color:var(--accent); } .badge.weak, .badge.keyword-only { border-color:var(--muted); }
.badge.stale { border-color:var(--warn); color:var(--warn); }
a { color:var(--accent); }
input, select { font:inherit; padding:.3rem .45rem; border:1px solid var(--line); border-radius:4px; background:var(--bg); color:var(--fg); }
button { font:inherit; padding:.3rem .7rem; border:1px solid var(--accent); background:var(--accent); color:var(--on-accent); border-radius:4px; }
details { margin:.4rem 0; } summary { cursor:pointer; color:var(--accent); }
.explain td { font-size:.88em; } .cards { display:grid; grid-template-columns:repeat(auto-fit, minmax(220px,1fr)); gap:.8rem; }
.card { border:1px solid var(--line); border-radius:6px; padding:.7rem .9rem; } .card .big { font-size:1.6rem; font-weight:700; }
.filters { display:flex; gap:.5rem; flex-wrap:wrap; align-items:end; margin-bottom:1rem; } .filters label { display:flex; flex-direction:column; font-size:.85em; color:var(--muted); }
blockquote { border-left:3px solid var(--line); margin:.4rem 0; padding:.2rem .8rem; color:var(--muted); }
.md { max-width:52rem; } .md h1 { font-size:1.25rem; margin-top:1.2rem; } .md h2 { font-size:1.1rem; } .md h3 { font-size:1rem; margin:1rem 0 .4rem; }
.md table { width:auto; margin:.6rem 0; } .md img { max-width:100%; } .md pre code { background:none; padding:0; } .md hr { border:0; border-top:1px solid var(--line); }
.book { display:grid; grid-template-columns:17rem minmax(0,1fr); gap:1.5rem; align-items:start; } .book nav { font-size:.92em; position:sticky; top:.5rem; }
.toc, .toc ul { list-style:none; padding-left:0; margin:0; } .toc ul { padding-left:1rem; } .toc li { margin:.25rem 0; } .toc .here { font-weight:600; }
.pager { display:flex; justify-content:space-between; gap:1rem; margin-top:2rem; border-top:1px solid var(--line); padding-top:.6rem; }
@media (max-width:800px) { .book { grid-template-columns:1fr; } .book nav { position:static; } }
.timeline li { margin:.3rem 0; } .timeline .dead { color:var(--muted); text-decoration:line-through; }
.badge.running { border-color:var(--accent); color:var(--accent); } .badge.done { border-color:var(--ok); color:var(--ok); }
.badge.failed, .badge.stalled, .badge.error { border-color:var(--warn); color:var(--warn); }
progress { width:7rem; height:.7rem; vertical-align:middle; accent-color:var(--accent); }
footer { color:var(--muted); font-size:.85em; padding:1rem; text-align:center; border-top:1px solid var(--line); margin-top:2rem; }
h1.quiet { position:absolute; width:1px; height:1px; overflow:hidden; clip-path:inset(50%); }
section { margin:0 0 1.75rem; } section h2 { margin-top:0; }
.headline { font-size:1.55rem; line-height:1.25; font-weight:600; margin:.5rem 0 0; text-wrap:balance; display:flex; gap:.7rem; align-items:baseline; }
.dot { flex:none; width:.6rem; height:.6rem; border-radius:50%; background:var(--ok); transform:translateY(-.12rem); }
.attention { margin:.5rem 0 0 1.3rem; color:var(--warn); } .attention a { color:inherit; }
.figures { display:grid; grid-template-columns:repeat(auto-fit, minmax(9rem,1fr)); border:1px solid var(--line); border-radius:8px; overflow:hidden; }
.figures > div { padding:.8rem 1rem; box-shadow:-1px -1px 0 var(--line); }
.figures .n { font-size:1.7rem; font-weight:700; line-height:1.1; font-variant-numeric:tabular-nums; } .figures .l { color:var(--muted); font-size:.9em; } .figures .s { color:var(--muted); font-size:.82em; }
.rows td, .rows th { vertical-align:middle; padding:.45rem .5rem; } .rows td:first-child, .rows th:first-child { padding-left:0; } .rows .num { white-space:nowrap; }
.name { font-weight:600; } .badge.left { border-style:dashed; }
.now { margin:0 0 .5rem; padding:.7rem .9rem; background:var(--soft); border-radius:8px; }
.kb { display:flex; flex-wrap:wrap; gap:.3rem 1.5rem; margin:0 0 .4rem; } .kb div { display:flex; gap:.4rem; align-items:baseline; } .kb dt { color:var(--muted); order:2; } .kb dd { margin:0; font-weight:600; font-variant-numeric:tabular-nums; }
.links, .controls { display:flex; gap:.4rem 1rem; flex-wrap:wrap; margin:.5rem 0 0; } .controls { color:var(--muted); font-size:.92em; border-top:1px solid var(--line); padding-top:.8rem; margin-bottom:1.5rem; }
meter { width:8rem; height:.55rem; vertical-align:middle; }
meter::-webkit-meter-bar { background:var(--soft); border:0; border-radius:99px; height:.55rem; }
meter::-webkit-meter-optimum-value { background:var(--accent); border-radius:99px; }
meter::-moz-meter-bar { background:var(--accent); border-radius:99px; }
@media (max-width:640px) { .wide { display:none; } .headline { font-size:1.3rem; } meter { width:4rem; } }
`

var (
	uiRequests = obs.Default().Counter("memors_ui_requests_total", "UI page requests, by route and status.", "route", "status")
	uiSeconds  = obs.Default().Histogram("memors_ui_request_duration_seconds", "UI page render time.", obs.LatencyBuckets, "route")
)

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}
