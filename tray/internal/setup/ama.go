package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/tray/internal/ask"
	"github.com/kKEo/memors/tray/internal/asklog"
	"github.com/kKEo/memors/tray/internal/menu"
)

// The Ask Me Anything window takes any question, and sends it where the
// person says: to any of the running servers' knowledge bases, together,
// to the web, or to none, when the model answers alone. It works as the
// Ask window does (package ask runs Claude Code; the page has no script
// and follows an answer by not finishing its response), with one
// conversation for the whole of memors-tray rather than one per server.
// The sources are picked for each question; the window remembers the last
// pick. A memory an answer cites links to the window of the server whose
// knowledge base returned it.

// amaKey is the Ask Me Anything conversation's key in Server.asks; the
// servers' keys are URLs or "kb:<name>".
const amaKey = "ama"

// amaPick is the sources one question went to.
type amaPick struct {
	Keys   []string // the servers' keys
	Labels []string // their knowledge bases, as the window names them, in the same order
	Web    bool
}

// sources names the sources for the record: the knowledge bases, then
// "web"; none when the model answered alone.
func (p *amaPick) sources() []string {
	out := slices.Clone(p.Labels)
	if p.Web {
		out = append(out, ask.WebSource)
	}
	return out
}

// Describe says where the question went, for the page.
func (p *amaPick) Describe() string {
	parts := slices.Clone(p.Labels)
	if p.Web {
		parts = append(parts, "the web")
	}
	switch len(parts) {
	case 0:
		return "the model alone"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// amaKB is a knowledge base the window can ask: one a running server
// serves.
type amaKB struct {
	Key, Label string
	Server     ask.Server
	Checked    bool // in the pick the page shows
}

// amaKBs lists the knowledge bases the window can ask, by name. Two
// servers of knowledge bases with the same name are told apart by host.
func (s *Server) amaKBs() []amaKB {
	if s.d.Servers == nil {
		return nil
	}
	var usable []menu.ServerView
	count := map[string]int{}
	for _, v := range s.d.Servers() {
		if v.URL == "" || v.MTLS || !v.State.Up() || v.State == menu.Stopping {
			continue
		}
		usable = append(usable, v)
		count[v.KB]++
	}
	var out []amaKB
	for _, v := range usable {
		label := v.KB
		if count[v.KB] > 1 {
			if u, err := url.Parse(v.URL); err == nil && u.Host != "" {
				label += " · " + u.Host
			}
		}
		out = append(out, amaKB{Key: v.Key, Label: label, Server: ask.Server{
			URL: v.URL, Auth: v.Auth, TokenFile: v.TokenFile, DefaultTokenFile: filepath.Join(s.d.Home, "http-token"),
		}})
	}
	slices.SortFunc(out, func(a, b amaKB) int { return cmp.Compare(a.Label, b.Label) })
	return out
}

// pickOf is the pick of keys (and the web) among kbs: keys of servers that
// are no longer running are left out.
func pickOf(kbs []amaKB, keys []string, web bool) *amaPick {
	p := &amaPick{Web: web}
	for _, kb := range kbs {
		if slices.Contains(keys, kb.Key) {
			p.Keys, p.Labels = append(p.Keys, kb.Key), append(p.Labels, kb.Label)
		}
	}
	return p
}

// pickByLabels is the pick of the knowledge bases named labels among kbs:
// a question from the record, asked again.
func pickByLabels(kbs []amaKB, labels []string) *amaPick {
	p := &amaPick{}
	for _, l := range labels {
		if l == ask.WebSource {
			p.Web = true
		}
	}
	for _, kb := range kbs {
		if slices.Contains(labels, kb.Label) {
			p.Keys, p.Labels = append(p.Keys, kb.Key), append(p.Labels, kb.Label)
		}
	}
	return p
}

// amaTarget is where a question with pick p goes. known links the memo://
// addresses the conversation cited so far, for a write-up, which cites
// what the answers cited.
func (s *Server) amaTarget(p *amaPick, kbs []amaKB, known map[string]string) target {
	src := ask.Sources{Web: p.Web}
	labels := map[string]string{}
	for _, kb := range kbs {
		if slices.Contains(p.Keys, kb.Key) {
			src.KBs = append(src.KBs, ask.NamedServer{Key: kb.Key, Label: kb.Label, Server: kb.Server})
			labels[kb.Key] = kb.Label
		}
	}
	return target{
		key: amaKey, what: "ama (" + p.Describe() + ")", pick: p, web: true,
		ask: func(ctx context.Context, q string, h []ask.Exchange, progress func(ask.Event)) (ask.Answer, error) {
			a, err := s.d.AskAny(ctx, src, q, h, progress)
			return a, amaError(err, src)
		},
		where: func(source string) string { return cmp.Or(labels[source], source) },
		link: func(uri string, origins map[string]string) string {
			if key := origins[uri]; key != "" {
				return memoLink(key, uri)
			}
			if h := known[uri]; h != "" {
				return h
			}
			if len(p.Keys) == 1 { // only one knowledge base it can be from
				return memoLink(p.Keys[0], uri)
			}
			return ""
		},
	}
}

// amaError says first what to do about a question that failed, given
// where it went, then what Claude Code said. Stopping, and Claude Code not
// being there, say what to do already.
func amaError(err error, src ask.Sources) error {
	if err == nil || errors.Is(err, ask.ErrStopped) || errors.Is(err, ask.ErrNotFound) {
		return err
	}
	var do string
	switch {
	case errors.Is(err, ask.ErrMTLS):
		do = "Untick the knowledge base whose server asks for a client certificate: Claude Code cannot present one."
	case src.Web:
		do = "Try again. If it fails again, untick the web: web search may not be available with the sign-in chosen in Ask settings."
	case len(src.KBs) > 0:
		do = "Check that the servers of the knowledge bases picked are running, then try again."
	default:
		do = "Try again. If it fails again, check the sign-in and the model in Ask settings."
	}
	return fmt.Errorf("%s Claude Code said: %w", do, err)
}

// known links the memo:// addresses c's answers cite. Call with s.mu held.
func known(c *conversation) map[string]string {
	out := map[string]string{}
	for _, e := range c.history {
		for _, so := range e.Sources {
			if strings.HasPrefix(so.URI, "memo://") {
				out[so.URI] = so.Href
			}
		}
	}
	return out
}

// webLinkRE matches a web address in an answer, up to where Markdown or
// prose ends it.
var webLinkRE = regexp.MustCompile(`https?://[^\s<>()\[\]"'` + "`" + `]+`)

// maxWebSources bounds the web pages an answer lists as its sources.
const maxWebSources = 20

// webLinks are the web addresses an answer gives, each once, in order.
func webLinks(text string) []string {
	var out []string
	for _, u := range webLinkRE.FindAllString(text, -1) {
		u = strings.TrimRight(u, ".,;:!?*_")
		if p, err := url.Parse(u); err != nil || p.Host == "" || slices.Contains(out, u) {
			continue
		}
		if out = append(out, u); len(out) == maxWebSources {
			break
		}
	}
	return out
}

// webTitle is what a web source's link says: the host and path, cut short.
func webTitle(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	t := strings.TrimPrefix(p.Host, "www.") + strings.TrimSuffix(p.Path, "/")
	if r := []rune(t); len(r) > 60 {
		t = string(r[:59]) + "…"
	}
	return t
}

// amaStarters are the questions an empty conversation offers.
var amaStarters = []string{
	"What do my knowledge bases hold, in a few lines each?",
	"What were the most important tech news this week?",
	"Explain how HTTPS keeps a connection private, in plain words.",
}

type amaData struct {
	History   []exchange
	Live      string   // the question being answered
	LiveSum   bool     // it is a write-up of the conversation, not a question
	LivePick  *amaPick // where it went
	Summaries bool
	KBs       []amaKB // the knowledge bases to pick from, with the pick
	Web       bool    // the web is in the pick
	WebNote   string  // why the web may not work with this sign-in
	Starters  []string
	ClaudeOK  bool
	ClaudeWhy string
	Copied    int
	Model     string
	Setup     string
	Past      []pastConv
}

// CanAsk reports whether the page offers the question box.
func (d amaData) CanAsk() bool { return d.ClaudeOK }

// CanSummarize reports whether the page offers to write the conversation
// up: there is an answer to write up, and nothing is being answered.
func (d amaData) CanSummarize() bool {
	if !d.Summaries || !d.CanAsk() || d.Live != "" {
		return false
	}
	for _, e := range d.History {
		if e.Summarizable() {
			return true
		}
	}
	return false
}

// Last is the 1-based index of the newest exchange.
func (d amaData) Last() int { return len(d.History) }

// Picked reports whether anything is in the pick.
func (d amaData) Picked() bool {
	if d.Web {
		return true
	}
	for _, kb := range d.KBs {
		if kb.Checked {
			return true
		}
	}
	return false
}

// webNote says, for a sign-in method, why a question to the web may fail.
func webNote(auth string) string {
	switch auth {
	case "bedrock", "vertex", "foundry":
		return "Web search may not be available when Claude Code signs in through " + map[string]string{
			"bedrock": "Amazon Bedrock", "vertex": "Google Vertex AI", "foundry": "Microsoft Foundry"}[auth] +
			". If a question to the web fails, choose another sign-in in Ask settings."
	}
	return ""
}

func (s *Server) amaPage(w http.ResponseWriter, r *http.Request) {
	if s.d.AskAny == nil {
		http.NotFound(w, r)
		return
	}
	d := amaData{Starters: amaStarters, Summaries: s.d.Summarize != nil}
	if copied, err := parseIndex(r.URL.Query().Get("copied")); err == nil {
		d.Copied = copied
	}
	cfg, _, _ := s.loadConfig()
	a := cfg.AskSettings()
	d.Model, d.Setup, d.WebNote = a.ModelName(), askSummary(a), webNote(a.Auth)
	d.ClaudeOK = true
	if s.d.FindClaude != nil {
		if _, err := s.d.FindClaude(cfg.ClaudeBinary); err != nil {
			d.ClaudeOK, d.ClaudeWhy = false, err.Error()
		}
	}
	d.KBs = s.amaKBs()
	s.mu.Lock()
	c := s.conv(amaKey)
	lt := c.live
	d.History = append([]exchange(nil), c.history...)
	if lt != nil {
		d.Live, d.LiveSum, d.LivePick = lt.question, lt.summary != nil, lt.pick
	}
	pick := c.pick
	current := c.id
	s.mu.Unlock()
	if pick == nil { // a new conversation asks every knowledge base
		for i := range d.KBs {
			d.KBs[i].Checked = true
		}
	} else {
		for i := range d.KBs {
			d.KBs[i].Checked = slices.Contains(pick.Keys, d.KBs[i].Key)
		}
		d.Web = pick.Web
	}
	d.Past = s.pastWhere(func(c asklog.Conversation) bool { return c.Entries[0].AMA }, current, time.Now())

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	p := page{Title: "Ask Me Anything", Data: d}
	if !s.part(w, "ama_top", p) {
		return
	}
	if lt != nil {
		if !s.follow(w, r, &lt.stream) {
			return // the window went away; claude carries on
		}
		s.mu.Lock()
		d.History, d.Live, d.LiveSum, d.LivePick = nil, "", false, nil
		if cur := s.asks[amaKey]; cur == c && c.live != lt && len(c.history) > 0 {
			d.History = append([]exchange(nil), c.history...)
		}
		s.mu.Unlock()
		p.Data = d
		if !s.part(w, "ama_landed", p) {
			return
		}
	}
	s.part(w, "ama_bottom", p)
}

// amaQuestion starts answering one question from the sources the form
// picked, which the window remembers, and sends the window back to the
// page, which follows it until the answer is in. A starter is a question
// too: its button sends the form, with the pick, in place of the box.
func (s *Server) amaQuestion(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if s.d.AskAny != nil {
		kbs := s.amaKBs()
		pick := pickOf(kbs, r.PostForm["kb"], r.PostForm.Get("web") != "")
		question := cmp.Or(strings.TrimSpace(r.PostForm.Get("question")), r.PostForm.Get("starter"))
		s.mu.Lock()
		s.conv(amaKey).pick = pick
		s.mu.Unlock()
		s.begin(s.amaTarget(pick, kbs, nil), question, nil, false)
	}
	http.Redirect(w, r, "/ama", http.StatusSeeOther)
}

// amaRetry asks the newest question again, in place of what came of it,
// from the sources it went to (those still running).
func (s *Server) amaRetry(w http.ResponseWriter, r *http.Request) {
	if s.d.AskAny != nil {
		kbs := s.amaKBs()
		s.mu.Lock()
		c := s.conv(amaKey)
		var pick *amaPick
		if n := len(c.history); n > 0 && c.history[n-1].Pick != nil {
			last := c.history[n-1].Pick
			pick = pickOf(kbs, last.Keys, last.Web)
		}
		k := known(c)
		s.mu.Unlock()
		if pick != nil {
			s.begin(s.amaTarget(pick, kbs, k), "", nil, true)
		}
	}
	http.Redirect(w, r, "/ama", http.StatusSeeOther)
}

// amaSummary writes the conversation up, as askSummary does.
func (s *Server) amaSummary(w http.ResponseWriter, r *http.Request) {
	s.amaWriteUp(w, r, false)
}

// amaRegenerate writes the newest write-up again, as askRegenerate does.
func (s *Server) amaRegenerate(w http.ResponseWriter, r *http.Request) {
	s.amaWriteUp(w, r, true)
}

func (s *Server) amaWriteUp(w http.ResponseWriter, r *http.Request, again bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if s.d.AskAny != nil && s.d.Summarize != nil {
		sum := ask.Summary{Style: r.PostForm.Get("style"), Details: r.PostForm.Get("details")}
		if again {
			sum.Revise = r.PostForm.Get("from") != "conversation"
		} else {
			sum = sum.Normal()
		}
		kbs := s.amaKBs()
		s.mu.Lock()
		c := s.conv(amaKey)
		pick, k := c.pick, known(c)
		s.mu.Unlock()
		if pick == nil {
			pick = &amaPick{}
		}
		s.begin(s.amaTarget(pick, kbs, k), "", &sum, again)
	}
	http.Redirect(w, r, "/ama", http.StatusSeeOther)
}

// amaStop stops the question being answered.
func (s *Server) amaStop(w http.ResponseWriter, r *http.Request) {
	s.stopConv(r, amaKey)
	http.Redirect(w, r, "/ama", http.StatusSeeOther)
}

// amaClear begins a new conversation; the pick stays.
func (s *Server) amaClear(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	var pick *amaPick
	if c := s.asks[amaKey]; c != nil {
		pick = c.pick
	}
	s.mu.Unlock()
	s.clearConv(amaKey)
	s.mu.Lock()
	s.conv(amaKey).pick = pick
	s.mu.Unlock()
	http.Redirect(w, r, "/ama", http.StatusSeeOther)
}

// amaCopy puts one answer on the clipboard, and comes back to it.
func (s *Server) amaCopy(w http.ResponseWriter, r *http.Request) {
	back := "/ama"
	if i, ok := s.copyAnswer(amaKey, r.FormValue("n")); ok {
		back = "/ama?copied=" + strconv.Itoa(i) + "#m" + strconv.Itoa(i)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// amaResume makes a conversation from the record the window's
// conversation again, as askResume does; its pick is that of its newest
// question, among the knowledge bases running now.
func (s *Server) amaResume(w http.ResponseWriter, r *http.Request) {
	id, at := r.FormValue("conversation"), r.FormValue("at")
	back := "/ama"
	s.mu.Lock()
	c := s.conv(amaKey)
	busy, current := c.live != nil, c.id == id
	s.mu.Unlock()
	if busy || id == "" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if !current {
		entries, err := s.asklog.Entries()
		if err != nil {
			s.d.Logf("ask history: %v", err)
		}
		kbs := s.amaKBs()
		var history []exchange
		var pick *amaPick
		for _, conv := range asklog.Conversations(entries) {
			if conv.ID == id && conv.Entries[0].AMA {
				for _, e := range conv.Entries {
					ex := amaExchangeOf(e)
					ex.Pick = pickByLabels(kbs, e.Sources)
					if e.Kind == "" {
						pick = ex.Pick
					}
					history = append(history, ex)
				}
				break
			}
		}
		if len(history) == 0 {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		s.mu.Lock()
		if c = s.conv(amaKey); c.live == nil {
			c = &conversation{id: id, history: trimHistory(history), pick: pick}
			s.asks[amaKey] = c
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	n := 0
	if c = s.conv(amaKey); c.id == id && at != "" {
		for i, e := range c.history {
			if e.ID == at {
				n = i + 1
			}
		}
	}
	s.mu.Unlock()
	if n > 0 {
		back += "#t" + strconv.Itoa(n)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// amaExchangeOf is an Ask Me Anything exchange as the record keeps it: a
// memory it cites links to the server it came from.
func amaExchangeOf(e asklog.Entry) exchange {
	return exchangeWith(e, func(uri string) string {
		if key := e.Origins[uri]; key != "" {
			return memoLink(key, uri)
		}
		return ""
	}, true)
}
