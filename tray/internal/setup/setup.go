// Package setup serves memors-tray's own pages to its windows: the wizard
// that downloads and installs memors-mcp and sets up a first knowledge base,
// and the settings form. Like memors-mcp's UI they are server-rendered forms
// with no JavaScript (the Ask page shows an answer in the making by sending
// its response piece by piece), served over HTTP on a loopback port. A window gets
// in through a link carrying a per-process secret (handed to it in
// process, never on a command line) and then holds a SameSite=Strict
// cookie; requests with another Host header, and cross-site form posts,
// are refused.
package setup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/installer"
	"github.com/kKEo/memors/tray/internal/menu"
	"github.com/kKEo/memors/tray/internal/update"
)

//go:embed templates/*.html style.css
var files embed.FS

// Releases finds and installs memors-mcp releases (*installer.Client).
type Releases interface {
	Latest(ctx context.Context) (installer.Release, error)
	Install(ctx context.Context, rel installer.Release, goarch, dir string, progress func(installer.Progress)) (string, error)
	InstallTray(ctx context.Context, rel installer.Release, bundle string, progress func(installer.Progress)) error
}

// Updates remembers the newest release (*update.Checker).
type Updates interface {
	Check(ctx context.Context) update.Result
	Last() update.Result
}

// LoginItem switches starting memors-tray at login (loginitem.Agent).
type LoginItem interface {
	Enabled() bool
	Enable() error
	Disable() error
}

// EventKind is something the menu-bar controller has to act on.
type EventKind int

// The events.
const (
	ConfigSaved    EventKind = iota // tray.json changed: reload it, look for memors-mcp again
	StartServer                     // start KB's server (unless it runs)
	RestartServers                  // restart the servers memors-tray started, to run a new memors-mcp
	TrayUpdated                     // a new MemoRS Tray is in place: relaunch
)

// Event is sent to the controller; it must not block.
type Event struct {
	Kind EventKind
	KB   string
}

// Deps is everything the pages reach outside themselves.
type Deps struct {
	Home          string
	TrayVersion   string
	GOARCH        string // the memors-mcp archive to install (arm64, amd64)
	Releases      Releases
	FindMemors    func(configured string) (string, error)
	MemorsVersion func(ctx context.Context, bin string) (string, error)
	Models        func(ctx context.Context, bin string) ([]Model, error)
	Login         LoginItem
	PortFree      func(addr string) bool
	Copy          func(text string) error
	OpenFile      func(path, how string) error
	Notify        func(Event)
	Logf          func(format string, args ...any)
	// Connection is a running server as the menu shows it, by its menu
	// key; the "Configure your agent" pages describe it.
	Connection func(server string) (menu.ServerView, bool)
	// Updates knows the newest release; nil disables the Updates page.
	Updates Updates
	// Ask answers a question about a running server's knowledge base
	// (*ask.Runner); FindClaude says whether Claude Code is there to do
	// it. Nil disables the Ask page.
	Ask        func(ctx context.Context, srv ask.Server, question string, history []ask.Exchange, progress func(ask.Event)) (ask.Answer, error)
	FindClaude func(configured string) (string, error)
	// AskAny answers a question from any mix of sources (*ask.Runner):
	// the Ask Me Anything window. Servers lists the servers the menu
	// shows, whose knowledge bases it can ask. Nil AskAny disables the
	// window.
	AskAny  func(ctx context.Context, src ask.Sources, question string, history []ask.Exchange, progress func(ask.Event)) (ask.Answer, error)
	Servers func() []menu.ServerView
	// Summarize writes a conversation up (*ask.Runner); nil leaves the
	// Ask page without its Summarize button.
	Summarize func(ctx context.Context, sum ask.Summary, history []ask.Exchange, progress func(ask.Event)) (ask.Answer, error)
	// OpenMemo shows a server's page at path (such as /doc/12) in that
	// server's window: a memory an answer cites.
	OpenMemo func(server, path string)
	// AppBundle is the MemoRS Tray.app to update in place, or why it
	// cannot be (installer.ErrNotUpdatable).
	AppBundle func() (string, error)
	// Job has Claude Code do a piece of work in a running server's
	// knowledge base with a named set of its tools (*ask.Runner): the
	// Tidy window's compaction and learning. Nil leaves the Tidy window
	// without them.
	Job func(ctx context.Context, srv ask.Server, j ask.Job, progress func(ask.Event)) (ask.Answer, error)
	// PickFolder asks the person for a folder with the system's panel,
	// and waits for the answer; false when they cancelled. Nil leaves
	// the Tidy settings with a path to type.
	PickFolder func(message string) (string, bool)
	// KB runs memors-mcp (bin) for one knowledge base, with env from
	// tray.json: what the Tidy window does on the person's behalf
	// (*kbcli.Client). Nil disables the Tidy window.
	KB func(bin, kb string, env map[string]string) KB
}

// cookieName holds the secret once a window has come in.
const cookieName = "memors_tray"

// Server serves the pages.
type Server struct {
	d      Deps
	secret string
	tmpl   *template.Template

	mu       sync.Mutex
	host     string // the only accepted Host header: the listener's address
	hs       *http.Server
	job      *job
	trayJob  *trayJob
	asks     map[string]*conversation // Ask windows, by server key
	asklog   *asklog.Log              // every question asked, on disk
	tidyLock map[string]bool          // knowledge bases the Tidy window is changing now, by name
	tidyRuns map[string]*tidyRun      // each knowledge base's current or last run, by name
	latest   *installer.Release
	latestAt time.Time
}

// New prepares a server; Serve or Start runs it.
func New(d Deps) (*Server, error) {
	t, err := template.New("").Funcs(funcs).ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{d: d, secret: rand.Text(), tmpl: t, asklog: asklog.Open(d.Home)}, nil
}

// Start listens on a free loopback port and serves until Close.
func Start(d Deps) (*Server, error) {
	s, err := New(d)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.Listen(ln)
	return s, nil
}

// Listen serves on ln in the background until Close. Requests must name
// ln's address as their Host; Origin and Entry are valid on return.
func (s *Server) Listen(ln net.Listener) {
	hs := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	s.mu.Lock()
	s.host, s.hs = ln.Addr().String(), hs
	s.mu.Unlock()
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.d.Logf("setup pages: %v", err)
		}
	}()
}

// Close stops serving.
func (s *Server) Close() error {
	s.mu.Lock()
	hs := s.hs
	s.mu.Unlock()
	if hs == nil {
		return nil
	}
	return hs.Close()
}

// Origin is the base URL the pages are served from.
func (s *Server) Origin() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return "http://" + s.host
}

// Entry is the link a window opens to land on page (such as /settings).
func (s *Server) Entry(page string) string {
	return s.Origin() + "/enter?" + url.Values{"k": {s.secret}, "next": {page}}.Encode()
}

// Handler is the whole site.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /enter", s.enter)
	mux.HandleFunc("GET /style.css", s.css)

	app := http.NewServeMux()
	app.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/settings", http.StatusSeeOther) })
	app.HandleFunc("GET /settings", s.settingsPage)
	app.HandleFunc("POST /settings", s.saveSettings)
	app.HandleFunc("POST /settings/open", s.openFromSettings)
	app.HandleFunc("POST /settings/folder", s.chooseFolder)
	app.HandleFunc("GET /settings/server/new", s.newServerPage)
	app.HandleFunc("POST /settings/server", s.addServer)
	app.HandleFunc("GET /settings/server/added", s.serverAdded)
	app.HandleFunc("POST /settings/server/copy", s.copyServerCommand)
	app.HandleFunc("GET /wizard", s.wizardWelcome)
	app.HandleFunc("GET /wizard/install", s.wizardInstall)
	app.HandleFunc("POST /wizard/install", s.startInstall)
	app.HandleFunc("GET /wizard/progress", s.wizardProgress)
	app.HandleFunc("POST /wizard/restart", s.restartServers)
	app.HandleFunc("GET /wizard/kb", s.wizardKB)
	app.HandleFunc("POST /wizard/kb", s.saveKB)
	app.HandleFunc("GET /wizard/done", s.wizardDone)
	app.HandleFunc("POST /wizard/copy", s.copyCommand)
	app.HandleFunc("GET /updates", s.updatesPage)
	app.HandleFunc("POST /updates/check", s.checkUpdates)
	app.HandleFunc("POST /updates/tray", s.startTrayUpdate)
	app.HandleFunc("GET /updates/progress", s.trayProgress)
	app.HandleFunc("GET /ask", s.askPage)
	app.HandleFunc("POST /ask", s.askQuestion)
	app.HandleFunc("POST /ask/retry", s.askRetry)
	app.HandleFunc("POST /ask/summary", s.askSummary)
	app.HandleFunc("POST /ask/regenerate", s.askRegenerate)
	app.HandleFunc("POST /ask/stop", s.askStop)
	app.HandleFunc("GET /ask/open", s.askOpen)
	app.HandleFunc("POST /ask/clear", s.askClear)
	app.HandleFunc("POST /ask/resume", s.askResume)
	app.HandleFunc("POST /ask/carry", s.askCarry)
	app.HandleFunc("POST /ask/copy", s.askCopy)
	app.HandleFunc("GET /ask/log", s.askLogPage)
	app.HandleFunc("POST /ask/log/clear", s.askLogClear)
	app.HandleFunc("POST /ask/log/open", s.askLogOpen)
	app.HandleFunc("GET /ama", s.amaPage)
	app.HandleFunc("POST /ama", s.amaQuestion)
	app.HandleFunc("POST /ama/retry", s.amaRetry)
	app.HandleFunc("POST /ama/summary", s.amaSummary)
	app.HandleFunc("POST /ama/regenerate", s.amaRegenerate)
	app.HandleFunc("POST /ama/stop", s.amaStop)
	app.HandleFunc("POST /ama/clear", s.amaClear)
	app.HandleFunc("POST /ama/copy", s.amaCopy)
	app.HandleFunc("POST /ama/resume", s.amaResume)
	app.HandleFunc("GET /tidy", s.tidyPage)
	app.HandleFunc("POST /tidy/scan", s.tidyScan)
	app.HandleFunc("GET /tidy/compact", s.tidyCompactPage)
	app.HandleFunc("POST /tidy/compact", s.tidyCompactStart)
	app.HandleFunc("POST /tidy/stop", s.tidyStop)
	app.HandleFunc("GET /tidy/documents", s.tidyDocsPage)
	app.HandleFunc("POST /tidy/documents", s.tidyDocsStart)
	app.HandleFunc("POST /tidy/documents/gone", s.tidyGoneFile)
	app.HandleFunc("GET /tidy/decisions", s.tidyDecisionsPage)
	app.HandleFunc("POST /tidy/decide", s.tidyDecide)
	app.HandleFunc("GET /tidy/promote", s.tidyPromotePage)
	app.HandleFunc("POST /tidy/promote", s.tidyPromote)
	app.HandleFunc("GET /connect", s.connectChoose)
	app.HandleFunc("GET /connect/{agent}", s.connectStep)
	app.HandleFunc("POST /connect/copy", s.connectCopy)
	app.HandleFunc("POST /connect/open", s.connectOpen)
	mux.Handle("/", s.authed(http.NewCrossOriginProtection().Handler(app)))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		host := s.host
		s.mu.Unlock()
		if host == "" || r.Host != host {
			http.Error(w, "unexpected Host header", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self' data:; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// enter trades the secret in the link for the session cookie.
func (s *Server) enter(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("k")), []byte(s.secret)) != 1 {
		http.Error(w, "Open this page from the MemoRS Tray menu.", http.StatusForbidden)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.secret, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, safePath(r.URL.Query().Get("next")), http.StatusSeeOther)
}

func (s *Server) authed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.secret)) != 1 {
			http.Error(w, "Open this page from the MemoRS Tray menu.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) css(w http.ResponseWriter, _ *http.Request) {
	b, _ := files.ReadFile("style.css")
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(b)
}

// page is what every template gets.
type page struct {
	Title   string
	Refresh int      // seconds; 0 = no automatic reload
	Step    int      // the current step, from 1; 0 on pages without steps
	Steps   []string // the step indicator; the wizard's when empty
	Data    any
}

// wizardSteps label the setup assistant's step indicator.
var wizardSteps = []string{"Welcome", "Install", "Knowledge base", "Connect"}

func (s *Server) render(w http.ResponseWriter, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if p.Step > 0 && p.Steps == nil {
		p.Steps = wizardSteps
	}
	if err := s.tmpl.ExecuteTemplate(w, name, p); err != nil {
		s.d.Logf("render %s: %v", name, err)
	}
}

// safePath keeps redirects on this site.
func safePath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return "/settings"
	}
	return p
}

var funcs = template.FuncMap{
	"mb": func(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) },
	"pct": func(done, total int64) int64 {
		if total <= 0 {
			return 0
		}
		return done * 100 / total
	},
	"tilde":    tilde,
	"problem":  problemHTML,
	"tidyLink": func(path, server, ns string) string { return tidyURL(path, server, ns) },
	"inc":      func(i int) int { return i + 1 },
	"dec":      func(i int) int { return i - 1 },
	"dict": func(kv ...any) map[string]any { // pairs: "key", value, ...
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[fmt.Sprint(kv[i])] = kv[i+1]
		}
		return m
	},
	"hasModel": func(models []Model, id string) bool {
		for _, m := range models {
			if m.ID == id {
				return true
			}
		}
		return false
	},
	"ago": func(t time.Time) string {
		d := time.Since(t).Round(time.Minute)
		switch {
		case d < time.Minute:
			return "just now"
		case d < time.Hour:
			return fmt.Sprintf("%d min ago", int(d.Minutes()))
		case d < 48*time.Hour:
			return fmt.Sprintf("%d h ago", int(d.Hours()))
		}
		return t.Local().Format("2 January 2006")
	},
	"date": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2 January 2006")
	},
}

// tilde shortens paths under the home folder to ~/... for display.
func tilde(s string) string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return strings.ReplaceAll(s, h+"/", "~/")
	}
	return s
}

// problemHTML shows a problem in a banner: its first line, which says what
// to do or what is wrong, and the lines after it, the detail, set smaller.
func problemHTML(text string) template.HTML {
	lead, detail, _ := strings.Cut(strings.TrimSpace(text), "\n")
	out := template.HTMLEscapeString(lead)
	if detail = strings.TrimSpace(detail); detail != "" {
		out = "<b>" + out + "</b><span class=\"detail\">" + template.HTMLEscapeString(detail) + "</span>"
	}
	return template.HTML(out)
}
