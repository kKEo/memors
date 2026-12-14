package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/internal/runfile"
	"github.com/kKEo/memors/tray/internal/client"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/installer"
	"github.com/kKEo/memors/tray/internal/menu"
	"github.com/kKEo/memors/tray/internal/supervisor"
	"github.com/kKEo/memors/tray/internal/update"
)

type fakeSup struct {
	mu       sync.Mutex
	children map[string]supervisor.Child
	starts   []supervisor.Spec
	stops    []string
	stopAll  int
	home     string
}

func (f *fakeSup) Start(bin string, spec supervisor.Spec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, spec)
	f.children[spec.KB] = supervisor.Child{Spec: spec, PID: 1000 + len(f.starts), State: supervisor.Running, Started: time.Now()}
	return nil
}

func (f *fakeSup) Stop(kb string, _ time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, kb)
	c := f.children[kb]
	c.State = supervisor.Stopped
	f.children[kb] = c
}

func (f *fakeSup) StopAll(time.Duration) { f.mu.Lock(); f.stopAll++; f.mu.Unlock() }

func (f *fakeSup) Snapshot() []supervisor.Child {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []supervisor.Child
	for _, c := range f.children {
		out = append(out, c)
	}
	return out
}

func (f *fakeSup) Running() int {
	n := 0
	for _, c := range f.Snapshot() {
		if c.State == supervisor.Running {
			n++
		}
	}
	return n
}

func (f *fakeSup) LogPath(kb string) string { return filepath.Join(f.home, "logs", "serve-"+kb+".log") }

type fakeWindows struct {
	opens    []string // key|url|origin
	messages []string
	open     map[string]bool
}

func (w *fakeWindows) Open(key, title, url, origin string) {
	w.opens = append(w.opens, key+"|"+url+"|"+origin)
	w.open[key] = true
}
func (w *fakeWindows) ShowMessage(key, text string) { w.messages = append(w.messages, key) }
func (w *fakeWindows) Has(key string) bool          { return w.open[key] }

type harness struct {
	t        *testing.T
	a        *App
	sup      *fakeSup
	win      *fakeWindows
	entries  []runfile.Entry
	snaps    map[string]live.Snapshot
	liveErr  map[string]error
	statsErr map[string]error
	items    []menu.Item
	title    string
	copied   []string
	opened   []string
	stoppedX []int
	now      time.Time
	quit     bool
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, snaps: map[string]live.Snapshot{}, liveErr: map[string]error{}, statsErr: map[string]error{}, now: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)}
	home := t.TempDir()
	h.sup = &fakeSup{children: map[string]supervisor.Child{}, home: home}
	h.win = &fakeWindows{open: map[string]bool{}}
	h.a = New(Deps{
		Home: home,
		Now:  func() time.Time { return h.now },
		Scan: func(string) ([]runfile.Entry, error) { return h.entries, nil },
		Live: func(_ context.Context, t client.Target) (live.Snapshot, error) {
			if err := h.liveErr[t.URL]; err != nil {
				return live.Snapshot{}, err
			}
			return h.snaps[t.URL], nil
		},
		StatsURL: func(_ context.Context, t client.Target, path string) (string, error) {
			if err := h.statsErr[t.URL]; err != nil {
				return "", err
			}
			if t.Auth == "token" {
				return t.URL + "/login?code=c&next=" + path, nil
			}
			return t.URL + path, nil
		},
		StopExternal: func(_ context.Context, e runfile.Entry) error {
			h.stoppedX = append(h.stoppedX, e.Info.PID)
			return nil
		},
		Gone:          func(int) bool { return true },
		Supervisor:    h.sup,
		FindMemors:    func(string) (string, error) { return "/bin/memors-mcp", nil },
		MemorsVersion: func(context.Context, string) (string, error) { return "v9", nil },
		PortFree:      func(string) bool { return true },
		Render:        func(items []menu.Item, title string) { h.items, h.title = items, title },
		Windows:       h.win,
		OpenURL:       func(u string) error { h.opened = append(h.opened, u); return nil },
		OpenFile:      func(string, string) error { return nil },
		Copy:          func(s string) error { h.copied = append(h.copied, s); return nil },
		Quit:          func() { h.quit = true },
		Logf:          func(string, ...any) {},
		Setup:         fakePages{},
	})
	return h
}

func (h *harness) server(pid int, kb, url, auth string) {
	h.entries = append(h.entries, runfile.Entry{Path: fmt.Sprintf("/run/serve-%d.json", pid), ModTime: h.now,
		Info: runfile.Info{Schema: 1, PID: pid, Instance: "i1", KB: kb, URL: url, Auth: auth, TokenFile: filepath.Join(h.a.d.Home, "http-token")}})
}

func (h *harness) tick() { h.t.Helper(); h.a.tick(context.Background()) }

func (h *harness) menuText() string {
	var b strings.Builder
	var walk func([]menu.Item, string)
	walk = func(items []menu.Item, ind string) {
		for _, it := range items {
			if !it.Separator {
				b.WriteString(ind + it.Title + "\n")
				walk(it.Children, ind+"  ")
			}
		}
	}
	walk(h.items, "")
	return b.String()
}

func TestAgentsAppearAndLeave(t *testing.T) {
	h := newHarness(t)
	h.server(41, "crportal", "http://127.0.0.1:8765", "none")
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1", Sessions: []live.Session{{Key: "k", Client: "claude-code", ClientVersion: "2.1", Open: true, Stream: true, LastSeen: h.now}}}
	h.tick()
	if h.title != "1" || !strings.Contains(h.menuText(), "● claude-code 2.1") || !strings.Contains(h.menuText(), "crportal · 127.0.0.1:8765 · running") {
		t.Fatalf("title %q, menu:\n%s", h.title, h.menuText())
	}
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	if h.title != "" || !strings.Contains(h.menuText(), "no agents connected") {
		t.Errorf("after the agent left: title %q, menu:\n%s", h.title, h.menuText())
	}
}

func TestUnreachableAfterRepeatedFailures(t *testing.T) {
	h := newHarness(t)
	h.server(41, "crportal", "http://127.0.0.1:8765", "none")
	h.liveErr["http://127.0.0.1:8765"] = fmt.Errorf("%w: refused", client.ErrUnreachable)
	for i := range failsBefore {
		h.tick()
		unreachable := strings.Contains(h.menuText(), "unreachable (not answering)")
		if want := i == failsBefore-1; unreachable != want {
			t.Fatalf("after %d failures unreachable=%v:\n%s", i+1, unreachable, h.menuText())
		}
	}
	h.liveErr["http://127.0.0.1:8765"] = client.ErrNotSupported
	h.a.polls = map[string]*poll{}
	h.tick()
	if !strings.Contains(h.menuText(), "too old for MemoRS Tray") {
		t.Errorf("old server not flagged at once:\n%s", h.menuText())
	}
}

func TestActions(t *testing.T) {
	h := newHarness(t)
	h.server(41, "crportal", "http://127.0.0.1:8765", "token")
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	key := "http://127.0.0.1:8765"
	ctx := context.Background()
	h.a.handle(ctx, menu.Action{Kind: menu.ConfigureAgent, Server: key, KB: "crportal"})
	if len(h.win.opens) != 1 || h.win.opens[0] != "tray:connect|http://127.0.0.1:1/enter?next=/connect?server=http%3A%2F%2F127.0.0.1%3A8765|http://127.0.0.1:1" {
		t.Errorf("configure opens = %q", h.win.opens)
	}
	if v, ok := h.a.Connection(key); !ok || v.KB != "crportal" || v.URL != key || v.Auth != "token" {
		t.Errorf("Connection(%s) = %+v, %v", key, v, ok)
	}
	if _, ok := h.a.Connection("http://127.0.0.1:9"); ok {
		t.Error("Connection found a server that is not there")
	}
	h.win.opens = nil
	h.a.handle(ctx, menu.Action{Kind: menu.OpenStats, Server: key})
	if len(h.win.opens) != 1 || h.win.opens[0] != key+"|"+key+"/login?code=c&next=/live|"+key {
		t.Errorf("window opens = %q", h.win.opens)
	}
	h.a.handle(ctx, menu.Action{Kind: menu.OpenBrowser, Server: key})
	if len(h.opened) != 1 || !strings.HasPrefix(h.opened[0], key+"/login?code=") {
		t.Errorf("browser opens = %q", h.opened)
	}

	// A server that comes back as a new process gets its window logged in again.
	h.snaps[key] = live.Snapshot{Schema: 1, Instance: "i2"}
	h.tick()
	if len(h.win.opens) != 2 {
		t.Errorf("window not re-opened after a restart: %q", h.win.opens)
	}
	// One that goes away gets a note in its window.
	h.entries = nil
	h.tick()
	if len(h.win.messages) != 1 {
		t.Errorf("window not told the server stopped: %q", h.win.messages)
	}
	h.a.handle(ctx, menu.Action{Kind: menu.Quit})
	if !h.quit || !h.a.quitting {
		t.Error("quit did not end the menu bar")
	}
}

func TestStartAssignsAndSavesAnAddress(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: menu.Start, KB: "crportal"})
	if len(h.sup.starts) != 1 || h.sup.starts[0].Addr != "127.0.0.1:8765" || h.sup.starts[0].KB != "crportal" {
		t.Fatalf("starts = %+v", h.sup.starts)
	}
	cfg, err := config.Load(config.Path(h.a.d.Home))
	if err != nil || cfg.Find("crportal") == nil || cfg.Find("crportal").Addr != "127.0.0.1:8765" {
		t.Errorf("tray.json = %+v, %v", cfg, err)
	}
	h.tick()
	if !strings.Contains(h.menuText(), "crportal · starting") || !strings.Contains(h.menuText(), "Quit MemoRS Tray (stops 1 server)") {
		t.Errorf("menu:\n%s", h.menuText())
	}
	// Its run file appears: the same row, now running and managed.
	h.server(1001, "crportal", "http://127.0.0.1:8765", "none")
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	if v := h.a.views["http://127.0.0.1:8765"]; !v.Managed || v.State != menu.Running {
		t.Errorf("view = %+v", v.ServerView)
	}
}

func TestStopAndRestart(t *testing.T) {
	h := newHarness(t)
	h.server(41, "ext", "http://127.0.0.1:8770", "none") // started elsewhere
	h.snaps["http://127.0.0.1:8770"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: menu.Stop, Server: "http://127.0.0.1:8770"})
	waitFor(t, func() bool { return !h.a.isBusy("ext") })
	if !slices.Equal(h.stoppedX, []int{41}) {
		t.Errorf("external stops = %v", h.stoppedX)
	}

	h.entries = nil
	h.a.handle(context.Background(), menu.Action{Kind: menu.Start, KB: "mine"})
	h.server(1001, "mine", "http://127.0.0.1:8765", "none")
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: menu.Restart, Server: "http://127.0.0.1:8765"})
	waitFor(t, func() bool { return !h.a.isBusy("mine") })
	select {
	case act := <-h.a.actions:
		if act.Kind != menu.Start || act.KB != "mine" {
			t.Errorf("restart queued %+v", act)
		}
	case <-time.After(time.Second):
		t.Fatal("restart did not queue a start")
	}
	if !slices.Equal(h.sup.stops, []string{"mine"}) {
		t.Errorf("managed stops = %v", h.sup.stops)
	}
}

func TestAutostart(t *testing.T) {
	h := newHarness(t)
	cfg := &config.Config{Servers: []config.Server{{KB: "a", Addr: "127.0.0.1:8765", Autostart: true}, {KB: "b", Addr: "127.0.0.1:8766", Autostart: true}, {KB: "c", Addr: "127.0.0.1:8767"}}}
	if err := cfg.Save(config.Path(h.a.d.Home)); err != nil {
		t.Fatal(err)
	}
	h.server(41, "b", "http://127.0.0.1:8766", "none") // already running
	h.tick()
	h.tick()
	if len(h.sup.starts) != 1 || h.sup.starts[0].KB != "a" {
		t.Errorf("autostarted %+v", h.sup.starts)
	}
	if !strings.Contains(h.menuText(), "c · stopped") {
		t.Errorf("configured server not listed:\n%s", h.menuText())
	}
}

func TestShutdown(t *testing.T) {
	h := newHarness(t)
	h.a.Shutdown()
	h.a.Shutdown()
	if h.sup.stopAll != 1 {
		t.Errorf("StopAll called %d times", h.sup.stopAll)
	}
	h2 := newHarness(t)
	no := false
	if err := (&config.Config{StopOnQuit: &no}).Save(config.Path(h2.a.d.Home)); err != nil {
		t.Fatal(err)
	}
	h2.a.Shutdown()
	if h2.sup.stopAll != 0 {
		t.Error("stop_on_quit false still stopped servers")
	}
}

func TestBadConfigIsShown(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(config.Path(h.a.d.Home), []byte(`{"servers":[{"kb":"x","addr":"8.8.8.8:1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if !strings.Contains(h.menuText(), "⚠ tray.json") {
		t.Errorf("config error not shown:\n%s", h.menuText())
	}
	h.a.report("start x", errors.New("boom"))
	h.tick()
	if !strings.Contains(h.menuText(), "⚠ start x: boom") {
		t.Errorf("action error not shown:\n%s", h.menuText())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A server too old for login links still opens: on its login page.
func TestOpenStatsOnAnOlderServer(t *testing.T) {
	h := newHarness(t)
	key := "http://127.0.0.1:8765"
	h.server(41, "old", key, "token")
	h.snaps[key] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.statsErr[key] = client.ErrNotSupported
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: menu.OpenStats, Server: key})
	if len(h.win.opens) != 1 || h.win.opens[0] != key+"|"+key+"/login?next=/live|"+key {
		t.Errorf("window opens = %q", h.win.opens)
	}
	h.statsErr[key] = client.ErrUnauthorized
	h.a.handle(context.Background(), menu.Action{Kind: menu.OpenStats, Server: key})
	h.tick()
	if len(h.win.opens) != 1 || !strings.Contains(h.menuText(), "⚠ open stats window: token refused") {
		t.Errorf("refused token not reported:\n%s", h.menuText())
	}
}

type fakePages struct{}

func (fakePages) Entry(page string) string { return "http://127.0.0.1:1/enter?next=" + page }
func (fakePages) Origin() string           { return "http://127.0.0.1:1" }

// First launch without memors-mcp and without settings: the setup assistant
// opens by itself, once.
func TestFirstRunOpensTheAssistant(t *testing.T) {
	h := newHarness(t)
	h.a.d.FindMemors = func(string) (string, error) { return "", errors.New("memors-mcp not found") }
	h.tick()
	h.tick()
	if len(h.win.opens) != 1 || h.win.opens[0] != "tray:setup|http://127.0.0.1:1/enter?next=/wizard|http://127.0.0.1:1" {
		t.Errorf("opens = %q", h.win.opens)
	}
	if h.items[0].Title != "Install memors-mcp…" {
		t.Errorf("first menu item = %q", h.items[0].Title)
	}

	h2 := newHarness(t)
	h2.a.d.FindMemors = h.a.d.FindMemors
	if err := (&config.Config{}).Save(config.Path(h2.a.d.Home)); err != nil {
		t.Fatal(err)
	}
	h2.tick()
	if len(h2.win.opens) != 0 {
		t.Errorf("the assistant opened although memors-tray was set up before: %q", h2.win.opens)
	}
	h2.a.handle(context.Background(), menu.Action{Kind: menu.OpenSettings})
	if len(h2.win.opens) != 1 || !strings.HasPrefix(h2.win.opens[0], "tray:settings|http://127.0.0.1:1/enter?next=/settings|") {
		t.Errorf("settings window = %q", h2.win.opens)
	}
	h2.a.handle(context.Background(), menu.Action{Kind: menu.AddServer})
	if len(h2.win.opens) != 2 || !strings.HasPrefix(h2.win.opens[1], "tray:settings|http://127.0.0.1:1/enter?next=/settings/server/new|") {
		t.Errorf("add-server window = %q", h2.win.opens)
	}
	h2.a.views = map[string]view{"http://127.0.0.1:8765": {ServerView: menu.ServerView{Key: "http://127.0.0.1:8765", KB: "work", URL: "http://127.0.0.1:8765", State: menu.Running}}}
	h2.a.handle(context.Background(), menu.Action{Kind: menu.AskKB, Server: "http://127.0.0.1:8765"})
	if len(h2.win.opens) != 3 || !strings.HasPrefix(h2.win.opens[2], "tray:ask:http://127.0.0.1:8765|http://127.0.0.1:1/enter?next=/ask?server=http%3A%2F%2F127.0.0.1%3A8765|") {
		t.Errorf("ask window = %q", h2.win.opens)
	}
	h2.a.handle(context.Background(), menu.Action{Kind: menu.TidyKB, Server: "http://127.0.0.1:8765"})
	if len(h2.win.opens) != 4 || !strings.HasPrefix(h2.win.opens[3], "tray:tidy:http://127.0.0.1:8765|http://127.0.0.1:1/enter?next=/tidy?server=http%3A%2F%2F127.0.0.1%3A8765|") {
		t.Errorf("tidy window = %q", h2.win.opens)
	}
	h2.a.handle(context.Background(), menu.Action{Kind: menu.AMA})
	if len(h2.win.opens) != 5 || !strings.HasPrefix(h2.win.opens[4], "tray:ama|http://127.0.0.1:1/enter?next=/ama|") {
		t.Errorf("ask-me-anything window = %q", h2.win.opens)
	}
	h2.a.rows = map[string]menu.ServerView{"http://127.0.0.1:8765": h2.a.views["http://127.0.0.1:8765"].ServerView}
	if got := h2.a.Servers(); len(got) != 1 || got[0].KB != "work" {
		t.Errorf("Servers = %+v", got)
	}
}

// The setup pages save tray.json and ask for a server: it starts with the
// saved settings, unless it already runs.
func TestStartIfStopped(t *testing.T) {
	h := newHarness(t)
	h.tick()
	cfg := &config.Config{Servers: []config.Server{{KB: "work", Addr: "127.0.0.1:8790", Auth: "token"}}}
	if err := cfg.Save(config.Path(h.a.d.Home)); err != nil {
		t.Fatal(err)
	}
	h.a.handle(context.Background(), menu.Action{Kind: startIfStopped, KB: "work"})
	if len(h.sup.starts) != 1 || h.sup.starts[0].Addr != "127.0.0.1:8790" || h.sup.starts[0].Auth != "token" {
		t.Fatalf("starts = %+v", h.sup.starts)
	}
	h.server(1001, "work", "http://127.0.0.1:8790", "token")
	h.snaps["http://127.0.0.1:8790"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: startIfStopped, KB: "work"})
	if len(h.sup.starts) != 1 {
		t.Errorf("a running server was started again: %+v", h.sup.starts)
	}
}

// After memors-mcp is updated, the servers memors-tray started restart; others
// are left alone.
func TestRestartManaged(t *testing.T) {
	h := newHarness(t)
	h.a.handle(context.Background(), menu.Action{Kind: menu.Start, KB: "mine"})
	h.server(1001, "mine", "http://127.0.0.1:8765", "none")
	h.server(41, "theirs", "http://127.0.0.1:8770", "none")
	h.snaps["http://127.0.0.1:8765"] = live.Snapshot{Schema: 1, Instance: "i1"}
	h.snaps["http://127.0.0.1:8770"] = live.Snapshot{Schema: 1, Instance: "i2"}
	h.tick()
	h.a.handle(context.Background(), menu.Action{Kind: restartManaged})
	waitFor(t, func() bool { return !h.a.isBusy("mine") })
	if !slices.Equal(h.sup.stops, []string{"mine"}) || len(h.stoppedX) != 0 {
		t.Errorf("stops = %v, external stops = %v", h.sup.stops, h.stoppedX)
	}
}

// fakeUpdates stands in for the release checker. The controller calls
// Check from a goroutine, so it is locked.
type fakeUpdates struct {
	mu     sync.Mutex
	due    bool
	tag    string
	checks int
}

func (f *fakeUpdates) Due() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.due }
func (f *fakeUpdates) Check(context.Context) update.Result {
	f.mu.Lock()
	f.checks++
	f.due = false
	f.mu.Unlock()
	return f.Last()
}
func (f *fakeUpdates) Last() update.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tag == "" {
		return update.Result{}
	}
	return update.Result{At: time.Now(), Release: installer.Release{Tag: f.tag}}
}
func (f *fakeUpdates) setDue(d bool) { f.mu.Lock(); f.due = d; f.mu.Unlock() }
func (f *fakeUpdates) count() int    { f.mu.Lock(); defer f.mu.Unlock(); return f.checks }

func TestUpdateCheckAndMenu(t *testing.T) {
	h := newHarness(t)
	u := &fakeUpdates{tag: "v2.0.0"}
	h.a.d.Updates, h.a.d.TrayVersion = u, "v1.0.0"
	h.a.d.MemorsVersion = func(context.Context, string) (string, error) { return "1.0.0", nil }
	h.tick()
	if u.count() != 0 {
		t.Error("checked although not due")
	}
	text := h.menuText()
	if !strings.Contains(text, "Update MemoRS Tray to v2.0.0…") || !strings.Contains(text, "Update memors-mcp to 2.0.0…") || !strings.Contains(text, "Check for Updates…") {
		t.Errorf("menu:\n%s", text)
	}
	u.setDue(true)
	h.tick()
	deadline := time.Now().Add(2 * time.Second)
	for u.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := u.count(); n != 1 {
		t.Errorf("background check ran %d times", n)
	}
	// Turned off in tray.json, a due check does not run.
	no := false
	if err := (&config.Config{CheckUpdates: &no}).Save(config.Path(h.a.d.Home)); err != nil {
		t.Fatal(err)
	}
	h.a.cfgMod = time.Time{}
	u.setDue(true)
	h.tick()
	time.Sleep(50 * time.Millisecond)
	if n := u.count(); n != 1 {
		t.Errorf("checked with check_updates off: %d", n)
	}
	// A development build is offered nothing.
	h.a.d.TrayVersion = "dev"
	h.tick()
	if strings.Contains(h.menuText(), "Update MemoRS Tray") {
		t.Errorf("dev build offered an update:\n%s", h.menuText())
	}
	ctx := context.Background()
	h.a.handle(ctx, menu.Action{Kind: menu.CheckUpdates})
	h.a.handle(ctx, menu.Action{Kind: menu.OpenUpdates})
	if len(h.win.opens) != 2 || !strings.HasPrefix(h.win.opens[0], "tray:updates|http://127.0.0.1:1/enter?next=/updates?check=1|") || !strings.HasPrefix(h.win.opens[1], "tray:updates|http://127.0.0.1:1/enter?next=/updates|") {
		t.Errorf("windows = %q", h.win.opens)
	}
}

func TestTrayUpdatedRelaunches(t *testing.T) {
	h := newHarness(t)
	relaunched, quit := make(chan struct{}, 1), make(chan struct{})
	h.a.d.Relaunch = func() error { relaunched <- struct{}{}; return nil }
	h.a.d.Quit = func() { close(quit) }
	old := relaunchAfter
	relaunchAfter = 0
	t.Cleanup(func() { relaunchAfter = old })
	h.tick()
	h.a.TrayUpdated()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.a.Run(ctx)
	select {
	case <-relaunched:
	case <-time.After(2 * time.Second):
		t.Fatal("no relaunch")
	}
	select {
	case <-quit:
	case <-time.After(2 * time.Second):
		t.Error("memors-tray did not quit after relaunching")
	}
}
