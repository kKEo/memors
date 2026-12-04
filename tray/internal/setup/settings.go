package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/config"
	"github.com/kKEo/memors/tray/internal/home"
)

// serverRow is one knowledge base in the settings table.
type serverRow struct {
	KB, Addr, Auth string
	Autostart      bool
}

type settingsData struct {
	Rev          string
	Saved        bool
	Notice       string
	Errors       []string
	Login        bool
	StopOnQuit   bool
	CheckUpdates bool
	TrayVersion  string
	MemorsMode   string // auto or path
	MemorsPath   string
	MemorsStatus string
	MemorsOK     bool
	Model        string
	Models       []Model
	DefaultModel string
	Servers      []serverRow
	Env          string
	Debug        bool
	ConfigPath   string
	LogsDir      string

	Tab    string   // the tab that shows
	Tabs   []choice // the tabs, in order
	Expert bool     // whether the advanced options show

	// The Ask section.
	Back            string // the server whose Ask window led here, for the way back
	ClaudePath      string
	ClaudeStatus    string
	ClaudeOK        bool
	AskAuth         string
	AskAuths        []choice
	AskSecretStored bool
	AskSecretName   string
	AskModel        string
	AskDefaultModel string
	AskEffort       string
	AskEfforts      []string
	AskTurns        string
	AskTimeout      string
	AskBudget       string
	AskInstructions string
	AskEnv          string

	// The Tidy section.
	TidyModel        string
	TidyDefaultModel string
	TidyEffort       string
	TidyTurns        string
	TidyTimeout      string
	TidyRounds       string
	TidyBudget       string
	TidyInstructions string
	TidyFolders      []folderRow
	TidyKBs          []string  // the knowledge bases a folder can belong in
	TidyNew          folderRow // the row that adds a folder, as far as it is filled in
	TidyPick         bool      // the system's folder panel can be offered
}

// folderRow is one folder in the settings table.
type folderRow struct {
	KB, Path, Namespace, Tags string
}

// choice is one option of a select.
type choice struct{ Value, Label string }

// askAuths are the ways Claude Code can sign in, as the form names them.
var askAuths = []choice{
	{"", "Claude Code's own sign-in"},
	{"api_key", "Anthropic API key"},
	{"oauth_token", "Long-lived token (claude setup-token)"},
	{"bedrock", "Amazon Bedrock"},
	{"vertex", "Google Vertex AI"},
	{"foundry", "Microsoft Foundry"},
}

// settingsTabs are the tabs of the settings form; the first is the one a
// plain /settings opens on.
var settingsTabs = []choice{
	{"general", "General"},
	{"servers", "Servers"},
	{"ask", "Ask"},
	{"tidy", "Tidy"},
}

// settingsTab is tab when it names a tab, else the first one.
func settingsTab(tab string) string {
	for _, c := range settingsTabs {
		if c.Value == tab {
			return tab
		}
	}
	return settingsTabs[0].Value
}

// askAuthLabel is the form's name for a sign-in method.
func askAuthLabel(auth string) string {
	for _, c := range askAuths {
		if c.Value == auth {
			return c.Label
		}
	}
	return auth
}

// askSummary is one line on how Ask runs Claude Code, besides the model,
// which the Ask page shows next to the question box.
func askSummary(a config.Ask) string {
	parts := []string{askAuthLabel(a.Auth)}
	if a.Effort != "" {
		parts = append(parts, a.Effort+" effort")
	}
	return strings.Join(parts, " · ")
}

// maxServers bounds the rows read back from a posted form.
const maxServers = 100

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	cfg, rev, err := s.loadConfig()
	d := s.settingsFrom(r.Context(), cfg)
	d.Rev = rev
	d.Saved = r.URL.Query().Get("saved") == "1"
	d.Back = s.backTo(r.URL.Query().Get("back"))
	d.Tab = settingsTab(r.URL.Query().Get("tab"))
	if err != nil {
		d.Errors = append(d.Errors, err.Error()+" (saving this form replaces it)")
	}
	s.render(w, "settings.html", page{Title: "Settings", Data: d})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	cur, rev, _ := s.loadConfig()
	if r.PostForm.Get("rev") != rev {
		d := s.settingsFrom(r.Context(), cur)
		d.Rev, d.Back = rev, s.backTo(r.PostForm.Get("back"))
		d.Tab = settingsTab(r.PostForm.Get("tab"))
		d.Notice = "tray.json changed while this form was open (MemoRS Tray adds a server when you start a new knowledge base). Nothing was saved: check the values below and save again."
		w.WriteHeader(http.StatusConflict)
		s.render(w, "settings.html", page{Title: "Settings", Data: d})
		return
	}
	next, errs := s.fromForm(r.PostForm, cur)
	auth := next.AskSettings().Auth
	secret := strings.TrimSpace(r.PostForm.Get("ask_secret"))
	if file := ask.SecretFile(s.d.Home, auth); file == "" {
		secret = "" // this sign-in takes none
	} else if secret != "" {
		if err := ask.CheckSecret(secret); err != nil {
			errs = append(errs, fmt.Sprintf("Ask, %s: %v", ask.SecretName(auth), err))
		}
	} else if !ask.HasSecret(s.d.Home, auth) {
		errs = append(errs, fmt.Sprintf("Ask: enter the %s for the sign-in %q", ask.SecretName(auth), askAuthLabel(auth)))
	}
	if want := r.PostForm.Get("login") == "on"; want != s.d.Login.Enabled() {
		var err error
		if want {
			err = s.d.Login.Enable()
		} else {
			err = s.d.Login.Disable()
		}
		if err != nil {
			errs = append(errs, "Launch at login: "+err.Error())
		}
	}
	if len(errs) > 0 {
		d := s.settingsFrom(r.Context(), next)
		d.Rev, d.Errors, d.Back = rev, errs, s.backTo(r.PostForm.Get("back"))
		d.Tab = settingsTab(r.PostForm.Get("tab"))
		d.Expert = true // what is wrong may be an advanced option
		d.MemorsMode, d.MemorsPath = r.PostForm.Get("memors_mode"), r.PostForm.Get("memors_path")
		d.Env = r.PostForm.Get("env")
		d.ClaudePath, d.AskEnv = r.PostForm.Get("claude_path"), r.PostForm.Get("ask_env")
		d.AskTurns, d.AskTimeout, d.AskBudget = r.PostForm.Get("ask_max_turns"), r.PostForm.Get("ask_timeout"), r.PostForm.Get("ask_budget")
		d.TidyTurns, d.TidyTimeout = r.PostForm.Get("tidy_max_turns"), r.PostForm.Get("tidy_timeout")
		d.TidyRounds, d.TidyBudget = r.PostForm.Get("tidy_rounds"), r.PostForm.Get("tidy_budget")
		d.TidyFolders = folderRows(r.PostForm) // as typed, also the row that is wrong
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "settings.html", page{Title: "Settings", Data: d})
		return
	}
	if secret != "" { // before tray.json names the sign-in that needs it
		if err := ask.StoreSecret(s.d.Home, auth, secret); err != nil {
			http.Error(w, "saving the "+ask.SecretName(auth)+": "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	saved, err := config.SaveIf(config.Path(s.d.Home), next, rev)
	if err != nil {
		http.Error(w, "saving tray.json: "+err.Error(), http.StatusInternalServerError)
		return
	}
	q := url.Values{}
	if back := s.backTo(r.PostForm.Get("back")); back != "" {
		q.Set("back", back)
	}
	if tab := settingsTab(r.PostForm.Get("tab")); tab != settingsTabs[0].Value {
		q.Set("tab", tab)
	}
	if !saved { // changed between the check above and now
		http.Redirect(w, r, "/settings?"+q.Encode(), http.StatusSeeOther)
		return
	}
	if err := ask.ForgetSecrets(s.d.Home, auth); err != nil {
		s.d.Logf("settings: %v", err)
	}
	s.d.Notify(Event{Kind: ConfigSaved})
	q.Set("saved", "1")
	http.Redirect(w, r, "/settings?"+q.Encode(), http.StatusSeeOther)
}

// chooseFolder asks for a folder with the system's panel and gives the
// settings form back as it was posted, with the folder in the row that
// adds one. Nothing is saved: the form still has to be.
func (s *Server) chooseFolder(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f := r.PostForm
	cur, rev, _ := s.loadConfig()
	next, _ := s.fromForm(f, cur) // what is wrong with it is said when it is saved
	d := s.settingsFrom(r.Context(), next)
	d.Rev, d.Back, d.Tab = f.Get("rev"), s.backTo(f.Get("back")), "tidy"
	if d.Rev == "" {
		d.Rev = rev
	}
	d.MemorsMode, d.MemorsPath, d.Env = f.Get("memors_mode"), f.Get("memors_path"), f.Get("env")
	if d.MemorsMode == "" {
		d.MemorsMode = "auto"
	}
	d.ClaudePath, d.AskEnv = f.Get("claude_path"), f.Get("ask_env")
	d.AskTurns, d.AskTimeout, d.AskBudget = f.Get("ask_max_turns"), f.Get("ask_timeout"), f.Get("ask_budget")
	d.TidyTurns, d.TidyTimeout, d.TidyRounds, d.TidyBudget = f.Get("tidy_max_turns"), f.Get("tidy_timeout"), f.Get("tidy_rounds"), f.Get("tidy_budget")
	// The rows that are kept, as typed; the adding row is filled in below.
	n, _ := strconv.Atoi(f.Get("tidy_folders"))
	n = min(max(n, 0), maxFolderRows-1)
	d.TidyFolders = nil
	for i := range n {
		if f.Get(fmt.Sprintf("tf_remove_%d", i)) == "on" {
			continue
		}
		if row := folderRowAt(f, i); row.Path != "" {
			d.TidyFolders = append(d.TidyFolders, row)
		}
	}
	d.TidyNew = folderRowAt(f, n)
	if s.d.PickFolder == nil {
		d.Notice = "Type the folder's path in the last row."
	} else if path, ok := s.d.PickFolder("Choose a folder of documents and notes for a knowledge base"); ok {
		d.TidyNew.Path = path
		d.Notice = "Folder chosen: " + tilde(path) + ". Save to add it."
	}
	s.render(w, "settings.html", page{Title: "Settings", Data: d})
}

// folderRowAt reads row i of the folder table as it was typed.
func folderRowAt(f url.Values, i int) folderRow {
	return folderRow{KB: strings.TrimSpace(f.Get(fmt.Sprintf("tf_kb_%d", i))), Path: strings.TrimSpace(f.Get(fmt.Sprintf("tf_path_%d", i))),
		Namespace: strings.TrimSpace(f.Get(fmt.Sprintf("tf_ns_%d", i))), Tags: strings.TrimSpace(f.Get(fmt.Sprintf("tf_tags_%d", i)))}
}

// backTo is server when it names a running server with an Ask window,
// else empty.
func (s *Server) backTo(server string) string {
	if _, ok := s.askFor(server); !ok {
		return ""
	}
	return server
}

// fromForm builds the configuration a posted settings form describes.
// Per-server environment, which the form does not show, is kept; new
// servers come in through addServer.
func (s *Server) fromForm(f url.Values, cur *config.Config) (*config.Config, []string) {
	var errs []string
	next := &config.Config{Debug: f.Get("debug") == "on", Expert: f.Get("expert") == "on"}
	if f.Get("stop_on_quit") != "on" {
		no := false
		next.StopOnQuit = &no
	}
	if f.Get("check_updates") != "on" {
		no := false
		next.CheckUpdates = &no
	}
	if f.Get("memors_mode") == "path" {
		p := expandHome(strings.TrimSpace(f.Get("memors_path")))
		if !filepath.IsAbs(p) {
			errs = append(errs, "memors-mcp location: give the full path to the memors-mcp file, or choose Find automatically")
		} else if _, err := s.d.FindMemors(p); err != nil {
			errs = append(errs, "memors-mcp location: "+err.Error())
		}
		next.MemorsBinary = p
	}

	if p := strings.TrimSpace(f.Get("claude_path")); p != "" {
		p = expandHome(p)
		if !filepath.IsAbs(p) {
			errs = append(errs, "Claude Code location: give the full path to the claude file, or leave it empty to find it automatically")
		} else if s.d.FindClaude != nil {
			if _, err := s.d.FindClaude(p); err != nil {
				errs = append(errs, "Claude Code location: "+p+" is not an executable")
			}
		}
		next.ClaudeBinary = p
	}
	a, askErrs := askFromForm(f)
	errs = append(errs, askErrs...)
	if !a.IsZero() {
		next.Ask = &a
	}
	t, tidyErrs := tidyFromForm(f)
	errs = append(errs, tidyErrs...)
	if !t.IsZero() {
		next.Tidy = &t
	}

	env, envErrs := parseEnv(f.Get("env"))
	errs = append(errs, envErrs...)
	if m := strings.TrimSpace(f.Get("model")); m != "" {
		env["MEMORS_MODEL"] = m
	}
	if len(env) > 0 {
		next.Env = env
	}

	n, _ := strconv.Atoi(f.Get("servers"))
	for i := range min(n, maxServers) {
		kb := f.Get(fmt.Sprintf("kb_%d", i))
		if kb == "" || f.Get(fmt.Sprintf("remove_%d", i)) == "on" {
			continue
		}
		srv := config.Server{KB: kb, Addr: strings.TrimSpace(f.Get(fmt.Sprintf("addr_%d", i))),
			Auth: authOf(f.Get(fmt.Sprintf("auth_%d", i))), Autostart: f.Get(fmt.Sprintf("autostart_%d", i)) == "on"}
		if old := cur.Find(kb); old != nil {
			srv.Env = old.Env
		}
		next.Servers = append(next.Servers, srv)
	}
	if err := next.Validate(); err != nil {
		errs = append(errs, err.Error())
	}
	return next, errs
}

// askFromForm reads the Ask section. A limit typed as its default is
// left out of tray.json.
func askFromForm(f url.Values) (config.Ask, []string) {
	var errs []string
	a := config.Ask{
		Auth:         strings.TrimSpace(f.Get("ask_auth")),
		Model:        strings.TrimSpace(f.Get("ask_model")),
		Effort:       strings.TrimSpace(f.Get("ask_effort")),
		Instructions: strings.TrimSpace(strings.ReplaceAll(f.Get("ask_instructions"), "\r\n", "\n")),
	}
	number := func(field, what string, def int) int {
		v := strings.TrimSpace(f.Get(field))
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, "Ask, "+what+": "+strconv.Quote(v)+" is not a whole number")
			return 0
		}
		if n == def {
			return 0
		}
		if n == 0 {
			return -1 // out of range, for Validate to say so
		}
		return n
	}
	a.MaxTurns = number("ask_max_turns", "steps per answer", config.DefaultAskTurns)
	a.TimeoutSeconds = number("ask_timeout", "time limit", config.DefaultAskTimeout)
	if v := strings.TrimPrefix(strings.TrimSpace(f.Get("ask_budget")), "$"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n != n {
			errs = append(errs, "Ask, cost limit: "+strconv.Quote(v)+" is not an amount in US dollars")
		} else {
			a.MaxBudgetUSD = n
		}
	}
	env, envErrs := parseLines(f.Get("ask_env"), "Ask, environment for Claude Code")
	errs = append(errs, envErrs...)
	if len(env) > 0 {
		a.Env = env
	}
	return a, errs
}

// maxFolderRows bounds the folder rows read back from a posted form.
const maxFolderRows = config.MaxTidyFolders + 1

// folderRows reads the folder table as it was typed: the rows kept, then
// the row that adds one, when it names a path.
func folderRows(f url.Values) []folderRow {
	var rows []folderRow
	n, _ := strconv.Atoi(f.Get("tidy_folders"))
	for i := range min(max(n, 0)+1, maxFolderRows) { // the row after the last adds a folder
		row := folderRowAt(f, i)
		if row.Path == "" || f.Get(fmt.Sprintf("tf_remove_%d", i)) == "on" {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// tidyFromForm reads the Tidy section: how Claude Code tidies, and the
// folders of the person's own documents. A limit typed as its default is
// left out of tray.json. A folder must be there: one that is not is most
// likely a typing mistake, and would only fail later.
func tidyFromForm(f url.Values) (config.Tidy, []string) {
	var errs []string
	t := config.Tidy{
		Model:        strings.TrimSpace(f.Get("tidy_model")),
		Effort:       strings.TrimSpace(f.Get("tidy_effort")),
		Instructions: strings.TrimSpace(strings.ReplaceAll(f.Get("tidy_instructions"), "\r\n", "\n")),
	}
	number := func(field, what string, def int) int {
		v := strings.TrimSpace(f.Get(field))
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, "Tidy, "+what+": "+strconv.Quote(v)+" is not a whole number")
			return 0
		}
		if n == def {
			return 0
		}
		if n == 0 {
			return -1 // out of range, for Validate to say so
		}
		return n
	}
	t.MaxTurns = number("tidy_max_turns", "steps per round", config.DefaultTidyTurns)
	t.TimeoutSeconds = number("tidy_timeout", "time limit", config.DefaultTidyTimeout)
	t.Rounds = number("tidy_rounds", "rounds per run", config.DefaultTidyRounds)
	if v := strings.TrimPrefix(strings.TrimSpace(f.Get("tidy_budget")), "$"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		switch {
		case err != nil || n != n:
			errs = append(errs, "Tidy, cost limit: "+strconv.Quote(v)+" is not an amount in US dollars")
		case n == 0:
			errs = append(errs, "Tidy, cost limit: a run always has a limit; leave the field empty for the default")
		case n != config.DefaultTidyBudget:
			t.MaxBudgetUSD = n
		}
	}
	for _, row := range folderRows(f) {
		path := filepath.Clean(expandHome(row.Path))
		folder := config.Folder{KB: row.KB, Path: path, Tags: splitList(row.Tags)}
		if row.Namespace != "default" {
			folder.Namespace = row.Namespace
		}
		switch info, err := os.Stat(path); {
		case !filepath.IsAbs(path):
			// Validate says what a full path is.
		case err != nil:
			errs = append(errs, "Tidy, folder "+row.Path+": there is no such folder")
		case !info.IsDir():
			errs = append(errs, "Tidy, folder "+row.Path+": that is a file, not a folder")
		}
		if row.KB == "" {
			errs = append(errs, "Tidy, folder "+row.Path+": choose the knowledge base it belongs in")
		}
		t.Folders = append(t.Folders, folder)
	}
	return t, errs
}

// splitList reads a list typed with commas or spaces between its items.
func splitList(text string) []string {
	var out []string
	for _, item := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// settingsFrom fills the form from a configuration.
func (s *Server) settingsFrom(ctx context.Context, cfg *config.Config) settingsData {
	d := settingsData{
		Login:        s.d.Login.Enabled(),
		StopOnQuit:   cfg.StopsOnQuit(),
		CheckUpdates: cfg.ChecksUpdates(),
		TrayVersion:  s.d.TrayVersion,
		MemorsMode:   "auto",
		MemorsPath:   cfg.MemorsBinary,
		Model:        cfg.Env["MEMORS_MODEL"],
		Debug:        cfg.Debug,
		Tab:          settingsTabs[0].Value,
		Tabs:         settingsTabs,
		Expert:       cfg.Expert,
		ConfigPath:   config.Path(s.d.Home),
		LogsDir:      home.LogDir(s.d.Home),
	}
	if cfg.MemorsBinary != "" {
		d.MemorsMode = "path"
	}
	bin, version, err := s.memors(ctx, cfg)
	d.MemorsOK = err == nil
	d.MemorsStatus = memorsLine(bin, version, err)
	if d.MemorsOK {
		d.Models, _ = s.d.Models(ctx, bin)
		for _, m := range d.Models {
			if m.Default {
				d.DefaultModel = m.ID
			}
		}
	}
	for _, srv := range cfg.Servers {
		d.Servers = append(d.Servers, serverRow{KB: srv.KB, Addr: srv.Addr, Auth: authName(srv.Auth), Autostart: srv.Autostart})
	}
	var lines []string
	for k, v := range cfg.Env {
		if k != "MEMORS_MODEL" {
			lines = append(lines, k+"="+v)
		}
	}
	slices.Sort(lines)
	d.Env = strings.Join(lines, "\n")

	a := cfg.AskSettings()
	d.ClaudePath, d.ClaudeOK = cfg.ClaudeBinary, true
	if s.d.FindClaude != nil {
		if bin, err := s.d.FindClaude(cfg.ClaudeBinary); err != nil {
			d.ClaudeOK, d.ClaudeStatus = false, err.Error()
		} else {
			d.ClaudeStatus = "Claude Code at " + bin
		}
	}
	d.AskAuth, d.AskAuths = a.Auth, askAuths
	d.AskSecretName = ask.SecretName(a.Auth)
	d.AskSecretStored = ask.HasSecret(s.d.Home, a.Auth)
	d.AskModel, d.AskEffort, d.AskEfforts = a.Model, a.Effort, config.AskEfforts
	d.AskDefaultModel = config.DefaultAskModel
	d.AskTurns, d.AskTimeout = strconv.Itoa(a.Turns()), strconv.Itoa(a.Timeout())
	if a.MaxBudgetUSD > 0 {
		d.AskBudget = strconv.FormatFloat(a.MaxBudgetUSD, 'f', -1, 64)
	}
	d.AskInstructions = a.Instructions
	lines = nil
	for k, v := range a.Env {
		lines = append(lines, k+"="+v)
	}
	slices.Sort(lines)
	d.AskEnv = strings.Join(lines, "\n")

	t := cfg.TidySettings()
	d.TidyModel, d.TidyDefaultModel, d.TidyEffort = t.Model, config.DefaultTidyModel, t.Effort
	d.TidyTurns, d.TidyTimeout, d.TidyRounds = strconv.Itoa(t.Turns()), strconv.Itoa(t.Timeout()), strconv.Itoa(t.MaxRounds())
	d.TidyBudget = strconv.FormatFloat(t.Budget(), 'f', -1, 64)
	d.TidyInstructions = t.Instructions
	for _, f := range t.Folders {
		d.TidyFolders = append(d.TidyFolders, folderRow{KB: f.KB, Path: f.Path, Namespace: f.NS(), Tags: strings.Join(f.Tags, ", ")})
	}
	for _, srv := range cfg.Servers {
		d.TidyKBs = append(d.TidyKBs, srv.KB)
	}
	if kbs, err := home.KBs(s.d.Home); err == nil {
		d.TidyKBs = append(d.TidyKBs, kbs...)
	}
	for _, f := range t.Folders {
		d.TidyKBs = append(d.TidyKBs, f.KB)
	}
	slices.Sort(d.TidyKBs)
	d.TidyKBs = slices.Compact(d.TidyKBs)
	d.TidyPick = s.d.PickFolder != nil
	return d
}

func (s *Server) openFromSettings(w http.ResponseWriter, r *http.Request) {
	var err error
	switch r.FormValue("what") {
	case "config":
		path := config.Path(s.d.Home)
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			err = (&config.Config{}).Save(path)
		}
		if err == nil {
			err = s.d.OpenFile(path, "text")
		}
	case "logs":
		dir := home.LogDir(s.d.Home)
		if err = os.MkdirAll(dir, 0o700); err == nil {
			err = s.d.OpenFile(dir, "folder")
		}
	}
	if err != nil {
		s.d.Logf("settings: open %s: %v", r.FormValue("what"), err)
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// loadConfig reads tray.json and a revision string that changes whenever
// the file does. A broken file comes back as an empty configuration plus
// its error.
func (s *Server) loadConfig() (*config.Config, string, error) {
	path := config.Path(s.d.Home)
	rev := config.Revision(path)
	cfg, err := config.Load(path)
	if err != nil {
		return &config.Config{}, rev, err
	}
	return cfg, rev, nil
}

// memors finds memors-mcp the way the menu does, and asks its version.
func (s *Server) memors(ctx context.Context, cfg *config.Config) (bin, version string, err error) {
	bin, err = s.d.FindMemors(cfg.MemorsBinary)
	if err == nil {
		version, _ = s.d.MemorsVersion(ctx, bin)
	}
	return bin, version, err
}

func memorsLine(bin, version string, err error) string {
	if err != nil {
		return err.Error()
	}
	if version == "" {
		version = "(version unknown)"
	}
	return "memors-mcp " + version + " at " + bin
}

// parseEnv reads the servers' environment (parseLines), where the
// embedding model has a field of its own.
func parseEnv(text string) (map[string]string, []string) {
	env, errs := parseLines(text, "Environment")
	if _, ok := env["MEMORS_MODEL"]; ok {
		delete(env, "MEMORS_MODEL")
		errs = append(errs, "Environment: choose the embedding model with the field above, not MEMORS_MODEL here")
	}
	return env, errs
}

// parseLines reads KEY=value lines; blank lines and # comments are
// skipped. what names the field in an error.
func parseLines(text, what string) (map[string]string, []string) {
	env := map[string]string{}
	var errs []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			errs = append(errs, fmt.Sprintf("%s, line %d: write NAME=value", what, i+1))
			continue
		}
		env[k] = strings.TrimSpace(v)
	}
	return env, errs
}

func authOf(v string) string {
	if v == "token" {
		return "token"
	}
	return ""
}

func authName(v string) string {
	if v == "" {
		return "none"
	}
	return v
}

// expandHome turns a leading ~/ into the home directory.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, rest)
		}
	}
	return p
}
