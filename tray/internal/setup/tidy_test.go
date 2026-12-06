package setup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kKEo/memors/internal/live"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/kbcli"
	"github.com/kKEo/memors/tray/internal/menu"
)

// fakeKB stands in for memors-mcp: it answers from what a test put in it
// and records what the window asked it to do.
type fakeKB struct {
	mu      sync.Mutex
	bin, kb string
	env     map[string]string
	summary []kbcli.Namespace
	err     error // what every call fails with
	listing kbcli.Listing
	facts   []kbcli.Fact
	lines   []kbcli.IngestLine // what an ingest reports, for the files under the folder asked for
	calls   []string
	gate    chan struct{} // when set, a scan waits here
}

func (f *fakeKB) call(what string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, what)
	return f.err
}

func (f *fakeKB) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeKB) Summary(context.Context) ([]kbcli.Namespace, error) {
	if err := f.call("summary"); err != nil {
		return nil, err
	}
	return f.summary, nil
}

func (f *fakeKB) Items(_ context.Context, ns string, kinds []string, scan bool) (kbcli.Listing, error) {
	what := "items " + ns + " " + strings.Join(kinds, ",")
	if scan {
		what = "scan " + ns
	}
	if err := f.call(what); err != nil {
		return kbcli.Listing{}, err
	}
	if scan && f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := kbcli.Listing{Evidence: f.listing.Evidence}
	for _, it := range f.listing.Items {
		if (ns == "" || it.Namespace == ns) && (len(kinds) == 0 || contains(kinds, it.Kind)) {
			out.Items = append(out.Items, it)
		}
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (f *fakeKB) Submit(_ context.Context, id string, d kbcli.Decision) (kbcli.Report, error) {
	what := "submit " + id
	switch {
	case d.Skip:
		what += " skip"
	case d.Keep != "":
		what += " keep " + d.Keep
	case d.Accept != nil && *d.Accept:
		what += " accept"
	case d.Accept != nil:
		what += " reject"
	case d.Reviewed:
		what += " reviewed"
	}
	if d.Reason != "" {
		what += " because " + d.Reason
	}
	if err := f.call(what); err != nil {
		return kbcli.Report{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, it := range f.listing.Items {
		if it.ID == id {
			f.listing.Items = append(f.listing.Items[:i:i], f.listing.Items[i+1:]...)
			return kbcli.Report{ItemID: id, Kind: it.Kind, Applied: true}, nil
		}
	}
	return kbcli.Report{}, errors.New("memors-mcp submit: work item " + id + " not found")
}

func (f *fakeKB) Facts(_ context.Context, ns, trust string, limit, offset int) ([]kbcli.Fact, error) {
	if err := f.call("facts " + ns + " " + trust); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []kbcli.Fact
	for _, fact := range f.facts {
		if (ns == "" || fact.Namespace == ns) && (trust == "" || fact.Trust == trust) {
			all = append(all, fact)
		}
	}
	if offset > len(all) {
		offset = len(all)
	}
	all = all[offset:]
	if limit < len(all) {
		all = all[:limit]
	}
	return all, nil
}

func (f *fakeKB) Promote(_ context.Context, uris []string, to, ifTrust string) ([]kbcli.TrustResult, error) {
	if err := f.call("promote " + strings.Join(uris, ",") + " to " + to + " if " + ifTrust); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var res []kbcli.TrustResult
	for _, u := range uris {
		r := kbcli.TrustResult{URI: u, To: to, Error: "not found"}
		for i := range f.facts {
			if f.facts[i].URI != u {
				continue
			}
			r.Error, r.From = "", f.facts[i].Trust
			if ifTrust != "" && f.facts[i].Trust != ifTrust {
				r.Skipped = "trust is " + f.facts[i].Trust + ", not " + ifTrust
			} else {
				f.facts[i].Trust, r.Applied = to, true
			}
		}
		res = append(res, r)
	}
	return res, nil
}

func (f *fakeKB) Forget(_ context.Context, uri, reason string) error {
	return f.call("forget " + uri + " because " + reason)
}

func (f *fakeKB) Ingest(_ context.Context, dir string, o kbcli.IngestOptions, onLine func(kbcli.IngestLine)) (kbcli.IngestSummary, error) {
	if err := f.call("ingest " + dir + " ns=" + o.Namespace + " tags=" + strings.Join(o.Tags, ",")); err != nil {
		return kbcli.IngestSummary{}, err
	}
	f.mu.Lock()
	lines := append([]kbcli.IngestLine(nil), f.lines...)
	f.mu.Unlock()
	sum := kbcli.IngestSummary{Summary: true}
	for _, l := range lines {
		if !strings.HasPrefix(l.Path, dir+"/") {
			continue
		}
		switch l.Status {
		case "new", "revised":
			sum.Written++
		case "unchanged":
			sum.Unchanged++
		case "skipped":
			sum.Skipped++
		case "error":
			sum.Failed++
		}
		if onLine != nil {
			onLine(l)
		}
	}
	return sum, nil
}

const tidyServer = "http://127.0.0.1:8765"

// tidyHarness is a harness whose server "work" runs and whose memors-mcp
// is a fakeKB.
func tidyHarness(t *testing.T) (*harness, *fakeKB) {
	t.Helper()
	h := newHarness(t)
	f := &fakeKB{summary: []kbcli.Namespace{
		{Namespace: "default", Open: map[string]int{"page": 2, "stale": 1, "conflict": 1}, Findings: map[string]int{"missing-page": 2, "contradiction": 1}, Facts: map[string]int{"agent": 4, "user": 1}},
		{Namespace: "notes", Open: map[string]int{}, Findings: map[string]int{}, Facts: map[string]int{"user": 2}},
	}}
	h.s.d.KB = func(bin, kb string, env map[string]string) KB {
		f.mu.Lock()
		f.bin, f.kb, f.env = bin, kb, env
		f.mu.Unlock()
		return f
	}
	h.setServer(func(v *menu.ServerView) {})
	return h, f
}

// setServer (re)describes the running server "work"; change adjusts it.
func (h *harness) setServer(change func(*menu.ServerView)) {
	v := menu.ServerView{Key: tidyServer, KB: "work", URL: tidyServer, State: menu.Running,
		Snapshot: &live.Snapshot{Version: "1.4.0", KB: "work", KBPath: filepath.Join(h.home, "kb", "work.db")}}
	change(&v)
	h.mu.Lock()
	h.servers = map[string]menu.ServerView{tidyServer: v}
	h.mu.Unlock()
}

func tidyPath(path string, more ...string) string {
	v := url.Values{"server": {tidyServer}}
	for i := 0; i+1 < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return path + "?" + v.Encode()
}

func tidyForm(more ...string) url.Values {
	v := url.Values{"server": {tidyServer}}
	for i := 0; i+1 < len(more); i += 2 {
		v.Add(more[i], more[i+1])
	}
	return v
}

// The overview counts what is left per namespace and links each count to
// the page that deals with it.
func TestTidyOverview(t *testing.T) {
	h, f := tidyHarness(t)
	if err := (&config.Config{Env: map[string]string{"MEMORS_MODEL": "potion"},
		Servers: []config.Server{{KB: "work", Addr: "127.0.0.1:8765", Env: map[string]string{"MEMORS_PROFILE": "notes"}}},
		Tidy:    &config.Tidy{Folders: []config.Folder{{KB: "work", Path: "/Users/me/Notes"}, {KB: "other", Path: "/Users/me/Other"}}},
	}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	body := h.enter(tidyPath("/tidy"))
	for _, want := range []string{
		"<h1>Tidy <b>work</b></h1>",
		`<a href="/tidy/compact?ns=default&amp;server=http%3A%2F%2F127.0.0.1%3A8765">3</a>`,
		`<a href="/tidy/decisions?ns=default&amp;server=http%3A%2F%2F127.0.0.1%3A8765">1</a>`,
		`<a href="/tidy/promote?ns=default&amp;server=http%3A%2F%2F127.0.0.1%3A8765">4</a>`,
		"1 contradiction, 2 missing pages",
		`class="current" aria-current="page">Overview</a>`,
		`<option value="default" selected>default</option>`,
		`<option value="notes">notes</option>`,
		"1 folder of your own documents and notes belongs in this knowledge base.",
		`<button>Look for new work</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview is missing %q", want)
		}
	}
	if strings.Contains(body, "Nothing is left to tidy") || strings.Contains(body, `class="banner warn"`) {
		t.Errorf("overview shows a banner it should not:\n%s", body)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bin != "/opt/fake/memors-mcp" || f.kb != "work" || f.env["MEMORS_MODEL"] != "potion" || f.env["MEMORS_PROFILE"] != "notes" {
		t.Errorf("memors-mcp was run as %q for %q with %v", f.bin, f.kb, f.env)
	}
}

func TestTidyOverviewCleanAndNamespaceChoice(t *testing.T) {
	h, f := tidyHarness(t)
	f.summary = []kbcli.Namespace{{Namespace: "notes", Open: map[string]int{}, Findings: map[string]int{}, Facts: map[string]int{"user": 2}}}
	body := h.enter(tidyPath("/tidy", "ns", "gone"))
	if !strings.Contains(body, "Nothing is left to tidy.") {
		t.Errorf("a clean knowledge base is not called clean:\n%s", body)
	}
	if strings.Contains(body, "<select") {
		t.Error("one namespace needs no chooser")
	}
	if !strings.Contains(body, `href="/tidy/compact?ns=notes&amp;server=`) {
		t.Error("the page did not fall back to the only namespace")
	}
}

// A server that is gone, a missing memors-mcp, another file under the same
// name and another version each say so; only the last two still show.
func TestTidyGuards(t *testing.T) {
	h, f := tidyHarness(t)

	if body := h.enter("/tidy?server=nope"); !strings.Contains(body, "This server is not running") {
		t.Errorf("an unknown server:\n%s", body)
	}

	h.memorsOK = false
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); !strings.Contains(body, "memors-mcp not found") || strings.Contains(body, "<h2>What is left</h2>") {
		t.Errorf("without memors-mcp:\n%s", body)
	}
	h.memorsOK = true

	h.setServer(func(v *menu.ServerView) { v.Snapshot.KBPath = "/srv/elsewhere/work.db" })
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); !strings.Contains(body, "outside MemoRS Tray") || strings.Contains(body, "<h2>What is left</h2>") {
		t.Errorf("another file:\n%s", body)
	}
	if len(f.seen()) != 0 {
		t.Errorf("memors-mcp was run for a knowledge base that is not this one: %v", f.seen())
	}

	h.setServer(func(v *menu.ServerView) { v.Snapshot.Version = "v1.3.0" })
	_, body := h.get(h.s.Origin() + tidyPath("/tidy"))
	if !strings.Contains(body, "The server runs memors-mcp v1.3.0 and the installed one is 1.4.0") || !strings.Contains(body, "<h2>What is left</h2>") {
		t.Errorf("another version:\n%s", body)
	}
	if !strings.Contains(body, `<button disabled>Look for new work</button>`) {
		t.Error("a scan is offered though nothing may be changed")
	}
	if code, _ := h.post("/tidy/scan", tidyForm()); code != 200 {
		t.Fatalf("scan: %d", code)
	}
	for _, c := range f.seen() {
		if strings.HasPrefix(c, "scan") {
			t.Errorf("a scan ran against a server of another version: %v", f.seen())
		}
	}

	// "v1.4.0" and "1.4.0" are the same version.
	h.setServer(func(v *menu.ServerView) { v.Snapshot.Version = "v1.4.0" })
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); strings.Contains(body, `class="banner warn"`) {
		t.Errorf("the same version is reported as another:\n%s", body)
	}

	h.setServer(func(v *menu.ServerView) { v.Snapshot = nil })
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); !strings.Contains(body, "does not answer right now") {
		t.Errorf("an unreachable server:\n%s", body)
	}

	f.err = errors.New(`memors-mcp tidy: knowledge base "work" does not exist`)
	h.setServer(func(v *menu.ServerView) {})
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); !strings.Contains(body, "does not exist") {
		t.Errorf("a failing memors-mcp:\n%s", body)
	}
}

// Looking for new work scans once, and not while another change runs.
func TestTidyScan(t *testing.T) {
	h, f := tidyHarness(t)
	h.enter(tidyPath("/tidy"))
	code, body := h.post("/tidy/scan", tidyForm("ns", "default"))
	if code != 200 || !strings.Contains(body, "Looked for new work.") {
		t.Fatalf("scan: %d\n%s", code, body)
	}
	if got := f.seen(); !contains(got, "scan ") {
		t.Fatalf("calls = %v", got)
	}

	f.gate = make(chan struct{})
	done := make(chan string)
	go func() {
		_, body := h.post("/tidy/scan", tidyForm())
		done <- body
	}()
	for !h.s.tidyBusy("work") {
	}
	if _, body := h.get(h.s.Origin() + tidyPath("/tidy")); !strings.Contains(body, `<button disabled>Look for new work</button>`) {
		t.Error("a second scan is offered while one runs")
	}
	if _, body := h.post("/tidy/scan", tidyForm()); !strings.Contains(body, "Something else is working on this knowledge base") {
		t.Errorf("a second scan was not refused:\n%s", body)
	}
	close(f.gate)
	if body := <-done; !strings.Contains(body, "Looked for new work.") {
		t.Errorf("the first scan:\n%s", body)
	}
	if h.s.tidyBusy("work") {
		t.Error("the knowledge base is still claimed after the scan")
	}
}

// The Tidy tab of Settings keeps the folders and the limits across a save,
// adds the folder typed in its last row, removes a ticked one, and leaves
// defaults out of tray.json.
func TestSettingsTidyTab(t *testing.T) {
	h := newHarness(t)
	notes, more := t.TempDir(), t.TempDir()
	old := &config.Config{Servers: []config.Server{{KB: "work", Addr: "127.0.0.1:8765"}},
		Tidy: &config.Tidy{Model: "opus", Rounds: 3, Folders: []config.Folder{{KB: "work", Path: notes, Namespace: "notes", Tags: []string{"mine"}}}}}
	if err := old.Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	body := h.enter("/settings?tab=tidy")
	lacks(t, "tidy tab", body, `value="tidy" data-nav checked>`, `<label for="tab-tidy">Tidy</label>`,
		`name="tf_path_0" value="`+tilde(notes)+`"`, `name="tf_ns_0" value="notes"`, `name="tf_tags_0" value="mine"`,
		`name="tidy_folders" value="1"`, `name="tf_path_1" value=""`, `name="tidy_model" value="opus"`, `name="tidy_rounds" value="3"`, `name="tidy_budget" value="5"`)

	form := func(more ...string) url.Values {
		v := url.Values{"rev": {rev(t, body)}, "tab": {"tidy"}, "stop_on_quit": {"on"}, "check_updates": {"on"},
			"servers": {"1"}, "kb_0": {"work"}, "addr_0": {"127.0.0.1:8765"},
			"tidy_folders": {"1"}, "tf_path_0": {notes}, "tf_kb_0": {"work"}, "tf_ns_0": {"notes"}, "tf_tags_0": {"mine"},
			"tidy_model": {"opus"}, "tidy_rounds": {"3"}, "tidy_max_turns": {"60"}, "tidy_timeout": {"900"}, "tidy_budget": {"5"}}
		for i := 0; i+1 < len(more); i += 2 {
			v.Set(more[i], more[i+1])
		}
		return v
	}
	// Saving the form as it loaded changes nothing about Tidy.
	code, got := h.post("/settings", form())
	if code != 200 || !strings.Contains(got, "Settings saved.") {
		t.Fatalf("save: %d\n%s", code, got)
	}
	ts := h.cfg().TidySettings()
	if ts.Model != "opus" || ts.Rounds != 3 || ts.MaxTurns != 0 || ts.TimeoutSeconds != 0 || ts.MaxBudgetUSD != 0 ||
		len(ts.Folders) != 1 || ts.Folders[0].Path != notes || ts.Folders[0].Namespace != "notes" || ts.Folders[0].Tags[0] != "mine" {
		t.Fatalf("after an unchanged save: %+v", ts)
	}

	// The last row adds a folder; limits that differ from their defaults are kept.
	body = got
	code, got = h.post("/settings", form("tf_path_1", more+"/", "tf_kb_1", "work", "tf_ns_1", "default", "tf_tags_1", "a, b  a", "tidy_budget", "$2.5", "tidy_timeout", "1200"))
	if code != 200 || !strings.Contains(got, "Settings saved.") {
		t.Fatalf("adding a folder: %d\n%s", code, got)
	}
	ts = h.cfg().TidySettings()
	if len(ts.Folders) != 2 || ts.Folders[1].Path != more || ts.Folders[1].Namespace != "" || !slices.Equal(ts.Folders[1].Tags, []string{"a", "b"}) ||
		ts.MaxBudgetUSD != 2.5 || ts.TimeoutSeconds != 1200 {
		t.Fatalf("after adding a folder: %+v", ts)
	}

	// What cannot work is refused, and the form comes back as typed.
	body = got
	for _, c := range []struct {
		field, value, want string
	}{
		{"tf_path_0", "/no/such/folder/anywhere", "there is no such folder"},
		{"tf_path_0", "Notes", "must be a full path"},
		{"tidy_budget", "0", "a run always has a limit"},
		{"tidy_budget", "lots", "is not an amount in US dollars"},
		{"tidy_rounds", "many", "is not a whole number"},
		{"tidy_rounds", "500", "rounds must be between 1 and 50"},
		{"tf_ns_0", "has space", "namespace"},
	} {
		code, got := h.post("/settings", form(c.field, c.value))
		if code != http.StatusUnprocessableEntity || !strings.Contains(got, c.want) || !strings.Contains(got, `value="tidy" data-nav checked>`) {
			t.Errorf("%s=%q: %d, want a refusal saying %q", c.field, c.value, code, c.want)
		}
		if c.field == "tf_path_0" && !strings.Contains(got, `name="tf_path_0" value="`+c.value+`"`) {
			t.Errorf("%s=%q: the form did not come back as typed", c.field, c.value)
		}
	}
	if ts := h.cfg().TidySettings(); len(ts.Folders) != 2 {
		t.Fatalf("a refused form changed tray.json: %+v", ts)
	}

	// Removing a folder, and typing every default, leaves no Tidy in tray.json.
	code, got = h.post("/settings", form("tf_remove_0", "on", "tidy_model", "", "tidy_rounds", "10"))
	if code != 200 || !strings.Contains(got, "Settings saved.") {
		t.Fatalf("removing: %d\n%s", code, got)
	}
	if c := h.cfg(); c.Tidy != nil {
		t.Errorf("all defaults and no folders still wrote tidy: %+v", *c.Tidy)
	}
	if len(h.cfg().Servers) != 1 {
		t.Error("saving the Tidy tab lost the servers")
	}
}

// Choose… asks for a folder with the system's panel and gives the form
// back as it was typed, with the folder in the adding row; nothing is
// saved until the form is.
func TestSettingsChooseFolder(t *testing.T) {
	h := newHarness(t)
	notes := t.TempDir()
	if err := (&config.Config{Servers: []config.Server{{KB: "work", Addr: "127.0.0.1:8765"}, {KB: "home", Addr: "127.0.0.1:8766"}},
		Tidy: &config.Tidy{Folders: []config.Folder{{KB: "work", Path: notes}}}}).Save(config.Path(h.home)); err != nil {
		t.Fatal(err)
	}
	body := h.enter("/settings?tab=tidy")
	if strings.Contains(body, "Choose…") {
		t.Error("the panel is offered though there is none")
	}
	picked, ok := t.TempDir(), true
	var asked []string
	h.s.d.PickFolder = func(message string) (string, bool) { asked = append(asked, message); return picked, ok }
	_, body = h.get(h.s.Origin() + "/settings?tab=tidy")
	lacks(t, "tidy tab with a panel", body, `<button formaction="/settings/folder" formnovalidate`, "Choose a folder, or type its path")
	// Return in a field must save, not open the panel: Save comes first.
	if save, choose := strings.Index(body, `<button class="implicit"`), strings.Index(body, `formaction="/settings/folder"`); save < 0 || save > choose {
		t.Errorf("the first button of the form is not Save (save at %d, choose at %d)", save, choose)
	}

	form := url.Values{"rev": {rev(t, body)}, "tab": {"tidy"}, "stop_on_quit": {"on"}, "check_updates": {"on"},
		"servers": {"2"}, "kb_0": {"work"}, "addr_0": {"127.0.0.1:8765"}, "kb_1": {"home"}, "addr_1": {"127.0.0.1:8766"},
		"tidy_folders": {"1"}, "tf_path_0": {notes}, "tf_kb_0": {"work"}, "tf_ns_0": {"default"},
		"tf_kb_1": {"home"}, "tf_ns_1": {"journal"}, "tidy_model": {"opus"}, "tidy_budget": {"2"}, "ask_model": {"sonnet"}}
	code, got := h.post("/settings/folder", form)
	if code != 200 {
		t.Fatalf("choose: %d", code)
	}
	lacks(t, "form after choosing", got, "Folder chosen: "+tilde(picked)+". Save to add it.", `value="tidy" data-nav checked>`,
		`name="tf_path_1" value="`+tilde(picked)+`"`, `<option value="home" selected>home</option>`, `name="tf_ns_1" value="journal"`,
		`name="tf_path_0" value="`+tilde(notes)+`"`, `name="tidy_folders" value="1"`,
		`name="tidy_model" value="opus"`, `name="tidy_budget" value="2"`, `name="ask_model" value="sonnet"`)
	if len(asked) != 1 || !strings.Contains(asked[0], "folder") {
		t.Errorf("asked = %q", asked)
	}
	if ts := h.cfg().TidySettings(); len(ts.Folders) != 1 || ts.Model != "" {
		t.Errorf("choosing a folder saved the form: %+v", ts)
	}
	// Saving what came back adds it.
	form.Set("tf_path_1", picked)
	if code, got := h.post("/settings", form); code != 200 || !strings.Contains(got, "Settings saved.") {
		t.Fatalf("save: %d\n%s", code, got)
	}
	if ts := h.cfg().TidySettings(); len(ts.Folders) != 2 || ts.Folders[1].Path != picked || ts.Folders[1].KB != "home" || ts.Folders[1].Namespace != "journal" || ts.Model != "opus" {
		t.Errorf("after saving: %+v", ts)
	}

	// A cancelled panel changes nothing, and keeps what was typed.
	ok = false
	form.Set("tf_path_2", "~/typed")
	form.Set("tidy_folders", "2")
	_, got = h.post("/settings/folder", form)
	if strings.Contains(got, "Folder chosen") || !strings.Contains(got, `name="tf_path_2" value="~/typed"`) {
		t.Errorf("a cancelled panel:\n%s", got)
	}
}

// A memors-mcp that is older than the tray has no tidy command. The page
// says what to do about it first, and what memors-mcp answered as a detail.
func TestTidyWithAnOlderMemors(t *testing.T) {
	h, f := tidyHarness(t)
	f.err = &kbcli.TooOld{Detail: `memors-mcp tidy: unknown command "tidy"`}
	h.enter(tidyPath("/tidy"))
	for _, path := range []string{"/tidy", "/tidy/compact", "/tidy/decisions", "/tidy/promote", "/tidy/documents"} {
		_, body := h.get(h.s.Origin() + tidyPath(path))
		if !strings.Contains(body, "<b>The installed memors-mcp is older than MemoRS Tray") || !strings.Contains(body, "Check for updates") {
			t.Errorf("%s does not say what to do:\n%s", path, body)
		}
		if !strings.Contains(body, `<span class="detail">memors-mcp `) || !strings.Contains(body, `answered: tidy: unknown command &#34;tidy&#34;</span>`) {
			t.Errorf("%s does not show what memors-mcp answered as the detail:\n%s", path, body)
		}
		if strings.Contains(body, "MEMORS_LOG") {
			t.Errorf("%s shows the usage text:\n%s", path, body)
		}
	}
}
