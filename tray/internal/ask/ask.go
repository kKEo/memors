// Package ask answers a question about a knowledge base by running Claude
// Code headless (claude -p) with nothing but that knowledge base's MemoRS
// MCP server attached: no settings, plugins, skills, hooks or built-in
// tools, so the answer comes from the knowledge base alone. How claude signs
// in, which model answers and the limits on one question come from the
// "ask" settings in tray.json (Options).
package ask

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/internal/httpauth"
	"github.com/kKEo/memors/tray/internal/config"
)

// ErrNotFound means no claude executable was found.
var ErrNotFound = errors.New("Claude Code (claude) not found: install it from https://claude.com/claude-code, or set claude_binary in tray.json")

// ErrStopped means the question was cancelled before claude answered.
var ErrStopped = errors.New("stopped")

// ErrMTLS: claude cannot present a client certificate from here.
var ErrMTLS = errors.New("this server asks for a client certificate (mTLS), which Claude Code cannot present from here")

// Options is how one question runs: tray.json's "ask" settings, with the
// key or token read from its file. The zero value is Claude Code as it is
// logged in, with its default model.
type Options struct {
	Binary       string // claude_binary; empty means search for it
	Auth         string // "", api_key, oauth_token, bedrock, vertex or foundry
	Secret       string // the API key or OAuth token Auth needs
	Model        string
	Effort       string
	MaxTurns     int           // 0 means config.DefaultAskTurns
	Timeout      time.Duration // 0 means config.DefaultAskTimeout
	MaxBudgetUSD float64       // 0 means no limit
	Instructions string        // added to the end of SystemPrompt
	Env          map[string]string
}

// Load reads the options from tray.json under homeDir, and the key or
// token the chosen sign-in needs from its file.
func Load(homeDir string) (Options, error) {
	cfg, err := config.Load(config.Path(homeDir))
	if err != nil {
		return Options{}, err
	}
	a := cfg.AskSettings()
	o := Options{
		Binary: cfg.ClaudeBinary, Auth: a.Auth, Model: a.ModelName(), Effort: a.Effort, MaxTurns: a.MaxTurns,
		Timeout: time.Duration(a.TimeoutSeconds) * time.Second, MaxBudgetUSD: a.MaxBudgetUSD,
		Instructions: a.Instructions, Env: a.Env,
	}
	if file := SecretFile(homeDir, a.Auth); file != "" {
		if o.Secret, err = readSecret(file); err != nil {
			return Options{}, fmt.Errorf("no %s is stored for Ask: enter it in Settings (%w)", SecretName(a.Auth), err)
		}
	}
	return o, nil
}

func (o Options) timeout() time.Duration {
	if o.Timeout <= 0 {
		return config.DefaultAskTimeout * time.Second
	}
	return o.Timeout
}

// turns is the step limit of one question.
func (o Options) turns() int {
	if o.MaxTurns <= 0 {
		return config.DefaultAskTurns
	}
	return o.MaxTurns
}

// SecretFile is where the key or token for a sign-in method is kept,
// readable by the owner only; empty when the method needs none.
func SecretFile(homeDir, auth string) string {
	switch auth {
	case "api_key":
		return filepath.Join(homeDir, "ask-api-key")
	case "oauth_token":
		return filepath.Join(homeDir, "ask-oauth-token")
	}
	return ""
}

// SecretName is what the secret of a sign-in method is called.
func SecretName(auth string) string {
	if auth == "oauth_token" {
		return "token"
	}
	return "API key"
}

// HasSecret reports whether a key or token is stored for auth.
func HasSecret(homeDir, auth string) bool {
	file := SecretFile(homeDir, auth)
	if file == "" {
		return false
	}
	_, err := readSecret(file)
	return err == nil
}

// CheckSecret says what is wrong with a key or token as typed.
func CheckSecret(secret string) error {
	switch {
	case secret == "":
		return errors.New("it is empty")
	case len(secret) > 4096:
		return errors.New("it is too long")
	case strings.ContainsFunc(secret, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return errors.New("it contains spaces or control characters")
	}
	return nil
}

// StoreSecret keeps the key or token for auth, replacing the one stored.
func StoreSecret(homeDir, auth, secret string) error {
	file := SecretFile(homeDir, auth)
	if file == "" {
		return fmt.Errorf("sign-in %q takes no key or token", auth)
	}
	if err := CheckSecret(secret); err != nil {
		return err
	}
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(homeDir, ".ask-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(secret + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// ForgetSecrets deletes the stored keys and tokens, except the one for
// keep: a secret does not outlive the sign-in method that used it.
func ForgetSecrets(homeDir, keep string) error {
	var errs []error
	for _, auth := range config.AskAuths {
		if file := SecretFile(homeDir, auth); file != "" && auth != keep {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func readSecret(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if err := CheckSecret(secret); err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	return secret, nil
}

// The variables that select how claude signs in. Choosing a sign-in
// method removes the others' from claude's environment, so the choice
// holds whatever MemoRS Tray itself was started with.
var authVars = map[string]string{
	"api_key":     "ANTHROPIC_API_KEY",
	"oauth_token": "CLAUDE_CODE_OAUTH_TOKEN",
	"bedrock":     "CLAUDE_CODE_USE_BEDROCK",
	"vertex":      "CLAUDE_CODE_USE_VERTEX",
	"foundry":     "CLAUDE_CODE_USE_FOUNDRY",
}

// Env is claude's environment: base, changed for o's sign-in method, with
// o.Env on top. With no method chosen base is passed on as it is.
func Env(base []string, o Options) []string {
	set := map[string]string{}
	var drop []string
	if own, ok := authVars[o.Auth]; ok {
		for _, name := range authVars {
			drop = append(drop, name)
		}
		drop = append(drop, "ANTHROPIC_AUTH_TOKEN")
		if o.Secret != "" {
			set[own] = o.Secret
		} else {
			set[own] = "1"
		}
	}
	for k, v := range o.Env {
		set[k] = v
	}
	if len(set) == 0 {
		return base
	}
	env := make([]string, 0, len(base)+len(set))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if _, replaced := set[name]; !replaced && !slices.Contains(drop, name) {
			env = append(env, kv)
		}
	}
	names := make([]string, 0, len(set))
	for k := range set {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		env = append(env, k+"="+set[k])
	}
	return env
}

// Server is the MemoRS server to ask.
type Server struct {
	URL              string // base URL, no /mcp
	Auth             string // none or token
	TokenFile        string // the server's token file; empty means DefaultTokenFile
	DefaultTokenFile string
	MTLS             bool
}

// Exchange is one earlier question and its answer; they give a follow-up
// question its context.
type Exchange struct {
	Question, Answer string
}

// Answer is what claude said, and what the run was: Ask fills everything
// but Text and Titles for a question that failed or was stopped too, as
// far as claude got to report it.
type Answer struct {
	Text  string
	Turns int
	Cost  float64 // USD, as claude reports it
	// CostKnown says claude reported a cost; one that was stopped or ran
	// out of time reports nothing.
	CostKnown bool
	Usage     Usage
	Models    []string // the models that worked on it, as claude names them
	// PerModel is the tokens and cost of each model that worked on it.
	PerModel []ModelUsage
	Took     time.Duration
	// APITook is the time claude spent waiting for the model.
	APITook time.Duration
	// SessionID is claude's session, and StopReason how it ended
	// (success, error_max_turns, error_max_budget_usd, ...).
	SessionID, StopReason string
	// How claude was run, from the settings.
	Auth, Model, Effort string
	MaxTurns            int
	Timeout             time.Duration
	MaxBudgetUSD        float64
	Instructions        bool // instructions were added to the system prompt
	// Titles names the memo:// addresses the knowledge base's tools
	// returned while claude worked, where a result gave a title.
	Titles map[string]string
	// Origins names, for a question with several knowledge bases (AskAny),
	// the key of the knowledge base whose tool returned each memo://
	// address: the same address can mean different things in two of them.
	Origins map[string]string
}

// Usage is the tokens one question took, summed over its steps.
type Usage struct {
	Input      int           `json:"input_tokens"`
	Output     int           `json:"output_tokens"`
	CacheRead  int           `json:"cache_read_input_tokens"`
	CacheWrite int           `json:"cache_creation_input_tokens"`
	Details    OutputDetails `json:"output_tokens_details"`
}

// OutputDetails breaks the output tokens down.
type OutputDetails struct {
	Thinking int `json:"thinking_tokens"`
}

// ModelUsage is the tokens and cost of one model, as claude reports it.
type ModelUsage struct {
	Model      string   `json:"-"`
	Input      int      `json:"inputTokens"`
	Output     int      `json:"outputTokens"`
	CacheRead  int      `json:"cacheReadInputTokens"`
	CacheWrite int      `json:"cacheCreationInputTokens"`
	Cost       *float64 `json:"costUSD"`
}

// Event is something claude did on the way to an answer, reported while
// it works: a knowledge-base tool it called, or the next piece of the text
// it is writing.
type Event struct {
	Tool   string // the tool called (search, read, explore, status); empty for text
	Detail string // what the tool was asked: the query or the address
	Text   string // more of the text claude is writing
	// Source is where the tool looked, for a question with several
	// sources (AskAny): the knowledge base's NamedServer.Key, or WebSource.
	// Empty otherwise.
	Source string
}

// Binary returns the claude to run: the configured path, else one on PATH
// or in a usual install directory (an app started from Finder gets a
// minimal PATH).
func Binary(configured string) (string, error) {
	userHome, _ := os.UserHomeDir()
	if configured != "" {
		p := expand(configured, userHome)
		if !executable(p) {
			return "", errors.New("claude_binary in tray.json is not an executable: " + configured)
		}
		return p, nil
	}
	var candidates []string
	if p, err := exec.LookPath("claude"); err == nil {
		candidates = append(candidates, p)
	}
	for _, dir := range []string{"~/.local/bin", "~/.claude/local", "/opt/homebrew/bin", "/usr/local/bin", "~/.npm-global/bin", "~/.bun/bin", "~/.volta/bin"} {
		candidates = append(candidates, filepath.Join(expand(dir, userHome), "claude"))
	}
	for _, p := range candidates {
		if executable(p) {
			if abs, err := filepath.Abs(p); err == nil {
				return abs, nil
			}
			return p, nil
		}
	}
	return "", ErrNotFound
}

// SystemPrompt tells claude what it is for.
const SystemPrompt = `You answer questions about one knowledge base, served by the "memors" MCP server. ` +
	`Always look in the knowledge base first with its tools (search, explore, read, status) and answer from what you find; ` +
	`never answer from general knowledge alone. When the knowledge base has nothing on the topic, say so plainly. ` +
	`Be concise and concrete. Write Markdown: short paragraphs, and a list, a table or a code block where it makes the answer easier to read. ` +
	`Cite your sources: after a statement, give the memo:// address it comes from, exactly as the tools returned it, so the reader can open it.`

// Args is the command line (after the executable) that asks prompt with
// the MCP configuration file at mcpConfig and nothing else attached, as o
// says. The isolation flags are not configurable.
func Args(mcpConfig, prompt string, o Options) []string {
	return args(SystemPrompt, mcpConfig, prompt, o)
}

// SummaryArgs is the command line that writes a conversation up: isolated
// as Args is, and with no MCP server either, so claude has no tools at all.
func SummaryArgs(prompt string, o Options) []string {
	return args(SummarySystemPrompt, "", prompt, o)
}

func args(system, mcpConfig, prompt string, o Options) []string {
	return argsWith(system, mcpConfig, prompt, o, nil)
}

// MemorsTools are the tools of the "memors" MCP server. A job names the
// ones it may call; every other one is denied by name, so that a tool the
// job has no business with is not even offered to the model.
var MemorsTools = []string{"ingest", "search", "read", "remember", "forget", "promote", "explore", "inquire", "compact", "submit", "status"}

// argsWith is args with the server's tools narrowed to tools; nil allows
// them all.
func argsWith(system, mcpConfig, prompt string, o Options, tools []string) []string {
	var mcp []string
	switch {
	case mcpConfig == "":
	case tools == nil:
		mcp = []string{"--mcp-config", mcpConfig, "--allowedTools", "mcp__memors__*"}
	default:
		var allow, deny []string
		for _, t := range MemorsTools {
			if slices.Contains(tools, t) {
				allow = append(allow, toolPrefix+t)
			} else {
				deny = append(deny, toolPrefix+t)
			}
		}
		mcp = []string{"--mcp-config", mcpConfig, "--allowedTools", strings.Join(allow, ","), "--disallowedTools", strings.Join(deny, ",")}
	}
	return build(system, "", mcp, prompt, o)
}

// build is the command line: claude isolated, with only the built-in tools
// named in builtins (comma-separated; "" for none) and the flags in extra
// that attach and allow MCP tools.
func build(system, builtins string, extra []string, prompt string, o Options) []string {
	args := []string{
		"-p", "--output-format", "stream-json", "--verbose", // one JSON event per line, as claude works
		"--include-partial-messages", // the answer's text as it is written
		"--setting-sources", "",      // no user or project settings: no plugins, hooks or MCP servers from them
		"--strict-mcp-config",      // no MCP servers but the one named next, if any
		"--disable-slash-commands", // no skills or commands
		"--tools", builtins,        // no built-in tools but these
		"--no-session-persistence",
		"--max-turns", strconv.Itoa(o.turns()),
		"--system-prompt", system,
	}
	args = append(args, extra...)
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	if o.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(o.MaxBudgetUSD, 'f', -1, 64))
	}
	if text := strings.TrimSpace(o.Instructions); text != "" {
		args = append(args, "--append-system-prompt="+text) // one argument: the text may start with a dash
	}
	return append(args, prompt)
}

// Prompt is the question with the earlier exchanges in front of it.
func Prompt(question string, history []Exchange) string {
	if len(history) == 0 {
		return question
	}
	var b strings.Builder
	b.WriteString("Earlier in this conversation (for context; answer only the last question):\n\n")
	for _, e := range history {
		fmt.Fprintf(&b, "Q: %s\nA: %s\n\n", strings.TrimSpace(e.Question), strings.TrimSpace(e.Answer))
	}
	b.WriteString("The question to answer now:\n")
	b.WriteString(question)
	return b.String()
}

// The ways a conversation is written up.
const (
	Compact = "compact" // a recap to carry on from, as Claude Code's /compact writes
	Article = "article" // a piece with a thesis, and the proof for it
)

// MaxSummaryDetails bounds what the reader asks of a write-up, in bytes.
const MaxSummaryDetails = 2000

// Summary is how to write a conversation up.
type Summary struct {
	Style   string // Compact or Article; anything else is Compact
	Details string // what the reader wants of it: purpose, audience, ...
	// Revise asks for an earlier write-up, Previous, to be revised as
	// Details says rather than written anew; Previous is ignored without it.
	Revise   bool
	Previous string
}

// Normal is s with a known style, and its details trimmed and bounded.
func (s Summary) Normal() Summary {
	if s.Style != Article {
		s.Style = Compact
	}
	s.Details = strings.TrimSpace(s.Details)
	if len(s.Details) > MaxSummaryDetails {
		s.Details = strings.TrimSpace(strings.ToValidUTF8(s.Details[:MaxSummaryDetails], ""))
	}
	s.Previous = strings.TrimSpace(s.Previous)
	if !s.Revise {
		s.Previous = ""
	}
	return s
}

// SummarySystemPrompt tells claude what a write-up is.
const SummarySystemPrompt = `You write up one conversation between a person and an assistant that answered from a knowledge base. ` +
	`The conversation is given to you whole, and you have no tools. Use only what the conversation says: add no facts of your own, ` +
	`and where it leaves something open or unsupported, say so plainly. ` +
	`Keep the memo:// addresses the answers cite: give each, exactly as written, after the statement it supports, so the reader can open it. ` +
	`Write Markdown. Give the write-up only: no preamble, and no remarks about the task.`

const compactBrief = `Write a summary of this conversation that someone could carry on from without reading it. ` +
	`Keep it compact and concrete, under these headings, leaving out one that would be empty: ` +
	`"What was asked" (the questions and what the person was after), ` +
	`"What was found" (the facts and answers that matter, as a list, each with its memo:// address), ` +
	`"Conclusions" (what follows from them), and ` +
	`"Still open" (what the knowledge base had nothing on, and the questions left unanswered).`

const articleBrief = `Write an article from this conversation. Give it a title. ` +
	`Open with the thesis: the one claim the conversation supports best, stated in a sentence or two. ` +
	`Then prove it: build the argument step by step from what the answers established, each step with the memo:// address of its evidence, ` +
	`and say where the evidence is thin or missing. End with a short conclusion that returns to the thesis. ` +
	`Write connected prose for a reader who has not seen the conversation; do not retell who asked what.`

// SummaryPrompt asks for the conversation in history to be written up as
// sum says.
func SummaryPrompt(sum Summary, history []Exchange) string {
	sum = sum.Normal()
	var b strings.Builder
	b.WriteString("The conversation:\n\n")
	for _, e := range history {
		fmt.Fprintf(&b, "Q: %s\nA: %s\n\n", strings.TrimSpace(e.Question), strings.TrimSpace(e.Answer))
	}
	if sum.Style == Article {
		b.WriteString(articleBrief)
	} else {
		b.WriteString(compactBrief)
	}
	if sum.Previous != "" {
		b.WriteString("\n\nYou wrote this up before. Revise that write-up rather than starting again: keep what is not asked to change, " +
			"and correct anything in it the conversation does not support. The earlier write-up:\n\n<<<\n")
		b.WriteString(sum.Previous)
		b.WriteString("\n>>>")
		if sum.Details != "" {
			b.WriteString("\n\nHow the reader wants it revised; follow this where it differs from the above:\n")
			b.WriteString(sum.Details)
		} else {
			b.WriteString("\n\nThe reader asks for nothing in particular: make it clearer and tighter.")
		}
		return b.String()
	}
	if sum.Details != "" {
		b.WriteString("\n\nWhat the reader asks of it (purpose, audience and the like); follow this where it differs from the above:\n")
		b.WriteString(sum.Details)
	}
	return b.String()
}

// MCPConfig is the --mcp-config content for srv.
func MCPConfig(srv Server) ([]byte, error) {
	entry, err := mcpEntry(srv)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"mcpServers": map[string]any{"memors": entry}})
}

// mcpEntry is srv's entry in an MCP configuration.
func mcpEntry(srv Server) (map[string]any, error) {
	if srv.MTLS {
		return nil, ErrMTLS
	}
	entry := map[string]any{"type": "http", "url": strings.TrimSuffix(srv.URL, "/") + "/mcp"}
	if srv.Auth == "token" {
		file := srv.TokenFile
		if file == "" {
			file = srv.DefaultTokenFile
		}
		tok, err := httpauth.Load(file)
		if err != nil {
			return nil, fmt.Errorf("read the server's token: %w", err)
		}
		entry["headers"] = map[string]string{"Authorization": "Bearer " + tok}
	}
	return entry, nil
}

// Runner runs claude.
type Runner struct {
	// Options are read for every question (Load), so a change in Settings
	// applies to the next one; nil means the defaults.
	Options func() (Options, error)
	Env     []string // the process environment; nil means this process's
	Logf    func(format string, args ...any)
}

// Ask runs one question against srv, calling progress (when not nil) for
// each thing claude does meanwhile. Cancelling ctx stops claude; the error
// is then ErrStopped. The MCP configuration (with the token, if any) goes
// into a private temporary directory that is also claude's working
// directory, and is removed afterwards.
func (r *Runner) Ask(ctx context.Context, srv Server, question string, history []Exchange, progress func(Event)) (Answer, error) {
	o, bin, err := r.prepare()
	if err != nil {
		return Answer{}, err
	}
	cfg, err := MCPConfig(srv)
	if err != nil {
		return Answer{}, err
	}
	return r.run(ctx, o, bin, "ask "+srv.URL, cfg, func(cfgPath string) []string {
		return Args(cfgPath, Prompt(question, history), o)
	}, progress)
}

// Summarize writes the conversation in history up as sum says, the way Ask
// answers a question, but from the conversation alone: claude gets no MCP
// server, so the knowledge base is not read again.
func (r *Runner) Summarize(ctx context.Context, sum Summary, history []Exchange, progress func(Event)) (Answer, error) {
	if len(history) == 0 {
		return Answer{}, errors.New("there is nothing to summarize yet")
	}
	o, bin, err := r.prepare()
	if err != nil {
		return Answer{}, err
	}
	return r.run(ctx, o, bin, "summarize ("+sum.Normal().Style+")", nil, func(string) []string {
		return SummaryArgs(SummaryPrompt(sum, history), o)
	}, progress)
}

// Job is a piece of work claude does in a knowledge base with a named set
// of its tools: writing the pages a compaction asks for, or notes and facts
// from documents. It signs in as Ask does; the model and the limits are its
// own.
type Job struct {
	Name   string // names the run in the log
	System string // the system prompt
	Prompt string
	// Tools are the server's tools the job may call, by their bare names
	// (compact, submit, ...). Every other tool of the server is denied.
	// promote and forget are never allowed, whatever is listed here.
	Tools        []string
	Model        string
	Effort       string
	MaxTurns     int
	Timeout      time.Duration
	MaxBudgetUSD float64
	Instructions string // added to the end of System
}

// humanOnly are the tools no job gets: raising trust and forgetting are a
// person's to do.
var humanOnly = []string{"promote", "forget"}

// JobArgs is the command line (after the executable) of a job.
func JobArgs(mcpConfig string, j Job, o Options) []string {
	tools := []string{}
	for _, t := range j.Tools {
		if slices.Contains(MemorsTools, t) && !slices.Contains(humanOnly, t) && !slices.Contains(tools, t) {
			tools = append(tools, t)
		}
	}
	return argsWith(j.System, mcpConfig, j.Prompt, o, tools)
}

// Job runs j against srv, as Ask runs a question: progress is called for
// each tool claude calls and each piece of text it writes, cancelling ctx
// stops it (ErrStopped), and the Answer says what the run cost.
func (r *Runner) Job(ctx context.Context, srv Server, j Job, progress func(Event)) (Answer, error) {
	o, bin, err := r.prepare()
	if err != nil {
		return Answer{}, err
	}
	if j.Model == "" {
		return Answer{}, errors.New("no model was named for the job")
	}
	o.Model, o.Effort, o.MaxTurns, o.Timeout, o.MaxBudgetUSD, o.Instructions = j.Model, j.Effort, j.MaxTurns, j.Timeout, j.MaxBudgetUSD, j.Instructions
	cfg, err := MCPConfig(srv)
	if err != nil {
		return Answer{}, err
	}
	return r.run(ctx, o, bin, j.Name+" "+srv.URL, cfg, func(cfgPath string) []string {
		return JobArgs(cfgPath, j, o)
	}, progress)
}

// prepare reads the options and finds claude.
func (r *Runner) prepare() (Options, string, error) {
	var o Options
	if r.Options != nil {
		var err error
		if o, err = r.Options(); err != nil {
			return Options{}, "", err
		}
	}
	bin, err := Binary(o.Binary)
	return o, bin, err
}

// run runs claude with the command line args builds, in a private temporary
// directory holding the MCP configuration cfg (when there is one), whose
// path args is given. what names the run in the log.
func (r *Runner) run(ctx context.Context, o Options, bin, what string, cfg []byte, args func(cfgPath string) []string, progress func(Event)) (Answer, error) {
	return r.runWith(ctx, o, bin, what, cfg, nil, args, progress)
}

// runWith is run for a question with several MCP servers: labels names,
// by MCP server name, what each one is called in events and origins.
func (r *Runner) runWith(ctx context.Context, o Options, bin, what string, cfg []byte, labels map[string]string, args func(cfgPath string) []string, progress func(Event)) (Answer, error) {
	dir, err := os.MkdirTemp("", "memors-ask-")
	if err != nil {
		return Answer{}, err
	}
	defer os.RemoveAll(dir)
	cfgPath := ""
	if cfg != nil {
		cfgPath = filepath.Join(dir, "mcp.json")
		if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
			return Answer{}, err
		}
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, o.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args(cfgPath)...)
	cmd.Dir = dir
	base := r.Env
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = Env(base, o)
	cmd.Stdin = nil                 // /dev/null: claude must not wait for piped input
	cmd.WaitDelay = 2 * time.Second // a child that keeps the pipe open does not hold up the answer
	var errb bytes.Buffer
	cmd.Stderr = &errb
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Answer{}, err
	}
	started := time.Now()
	var res result
	runErr := cmd.Start()
	if runErr == nil {
		res = readStream(stdout, labels, progress)
		runErr = cmd.Wait()
	}
	took := time.Since(started)
	if r.Logf != nil {
		r.Logf("%s: claude took %s (exit %v; sign-in %s, model %s)", what, took.Round(time.Millisecond), runErr, orDefault(o.Auth), orDefault(o.Model))
	}
	run := Answer{
		Turns: res.Turns, Usage: res.Usage, Models: res.models(), PerModel: res.perModel(), Took: took,
		APITook: time.Duration(res.APIMS) * time.Millisecond, SessionID: res.SessionID, StopReason: res.Subtype,
		Auth: o.Auth, Model: o.Model, Effort: o.Effort, MaxTurns: o.turns(), Timeout: o.timeout(), MaxBudgetUSD: o.MaxBudgetUSD,
		Instructions: strings.TrimSpace(o.Instructions) != "",
	}
	if res.Cost != nil {
		run.Cost, run.CostKnown = *res.Cost, true
	}
	if parent.Err() != nil {
		return run, ErrStopped
	}
	if !res.seen || (res.Result == "" && !res.IsError) {
		if ctx.Err() != nil {
			return run, fmt.Errorf("claude gave no answer within %s", o.timeout())
		}
		detail := strings.TrimSpace(errb.String())
		if detail == "" {
			detail = strings.TrimSpace(res.other)
		}
		if runErr != nil {
			return run, fmt.Errorf("claude failed: %v%s", runErr, tail(detail))
		}
		return run, fmt.Errorf("claude gave an unexpected answer%s", tail(detail))
	}
	if res.IsError {
		return run, fmt.Errorf("claude: %s", strings.TrimSpace(res.Result))
	}
	run.Text, run.Titles, run.Origins = strings.TrimSpace(res.Result), res.titles, res.origins
	return run, nil
}

// result is the last line of claude's output, and what was gathered on
// the way to it.
type result struct {
	Result  string   `json:"result"`
	IsError bool     `json:"is_error"`
	Turns   int      `json:"num_turns"`
	Cost    *float64 `json:"total_cost_usd"` // nil: none reported
	Usage   Usage    `json:"usage"`
	// ModelUsage is keyed by the name of each model that worked.
	ModelUsage map[string]ModelUsage `json:"modelUsage"`
	APIMS      int64                 `json:"duration_api_ms"`
	SessionID  string                `json:"session_id"`
	Subtype    string                `json:"subtype"`

	seen    bool              // a result line arrived
	titles  map[string]string // memo:// address to title, from tool results
	origins map[string]string // memo:// address to the key of the knowledge base that returned it
	other   string            // output that was not an event, for an error message
}

// models names the models that worked, in a fixed order.
func (r result) models() []string {
	if len(r.ModelUsage) == 0 {
		return nil
	}
	names := make([]string, 0, len(r.ModelUsage))
	for name := range r.ModelUsage {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// perModel is ModelUsage in the order of models.
func (r result) perModel() []ModelUsage {
	var out []ModelUsage
	for _, name := range r.models() {
		m := r.ModelUsage[name]
		m.Model = name
		out = append(out, m)
	}
	return out
}

// streamLine is one event of claude's stream-json output, as far as Ask
// reads it.
type streamLine struct {
	Type  string `json:"type"`
	Event struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"tool_use_result"`
}

// toolPrefix is how claude names the tools of the "memors" MCP server.
const toolPrefix = "mcp__memors__"

// readStream follows claude's output to its end, reporting tool calls and
// text to progress, and returns the result line. A plain JSON result (an
// older claude, or one that failed before it started) is read as well.
// labels, when not nil, names the MCP servers of a question with several
// sources (AskAny): their events carry the label as Source, and each
// memo:// address a tool returned is noted with the label it came from.
func readStream(out io.Reader, labels map[string]string, progress func(Event)) result {
	var res result
	calls := map[string]string{} // tool_use id to the label of the source it went to
	emit := func(e Event) {
		if progress != nil {
			progress(e)
		}
	}
	partial := false // the current message's text arrived in pieces already
	rd := bufio.NewReaderSize(out, 64<<10)
	for {
		raw, err := rd.ReadBytes('\n')
		if line := bytes.TrimSpace(raw); len(line) > 0 {
			var l streamLine
			if json.Unmarshal(line, &l) != nil {
				if len(res.other) < 4<<10 {
					res.other += string(line) + "\n"
				}
			} else {
				switch l.Type {
				case "stream_event":
					switch {
					case l.Event.Type == "message_start":
						partial = false
					case l.Event.Type == "content_block_delta" && l.Event.Delta.Type == "text_delta" && l.Event.Delta.Text != "":
						partial = true
						emit(Event{Text: l.Event.Delta.Text})
					}
				case "assistant":
					for _, b := range blocks(l.Message.Content) {
						switch b.Type {
						case "tool_use":
							tool, source := toolName(b.Name, labels)
							if b.ID != "" && source != "" {
								calls[b.ID] = source
							}
							emit(Event{Tool: tool, Detail: toolDetail(b.Input), Source: source})
						case "text":
							if !partial && b.Text != "" {
								emit(Event{Text: b.Text})
							}
						}
					}
				case "user":
					origin := "" // of the message's first tool result, for the result claude adds beside the blocks
					for _, b := range blocks(l.Message.Content) {
						if b.Type == "tool_result" {
							if origin == "" {
								origin = calls[b.ToolUseID]
							}
							res.noteTitles(b.Content, calls[b.ToolUseID])
						}
					}
					res.noteTitles(l.ToolUseResult, origin)
				case "result", "":
					titles, origins, other := res.titles, res.origins, res.other
					if json.Unmarshal(line, &res) == nil {
						res.seen = true
					}
					res.titles, res.origins, res.other = titles, origins, other
				}
			}
		}
		if err != nil {
			return res
		}
	}
}

// block is one part of a message's content.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`          // a tool_use's id
	ToolUseID string          `json:"tool_use_id"` // the tool_use a tool_result answers
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
}

func blocks(content json.RawMessage) []block {
	var bs []block
	_ = json.Unmarshal(content, &bs) // a plain string has no blocks
	return bs
}

// toolDetail is the one thing worth showing about a tool call: what was
// searched for, or the address that was read.
func toolDetail(input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, key := range []string{"query", "uri", "url", "entity", "topic", "name", "title", "statement", "question"} {
		if s, ok := in[key].(string); ok && strings.TrimSpace(s) != "" {
			s = strings.Join(strings.Fields(s), " ")
			if r := []rune(s); len(r) > 120 {
				s = string(r[:120]) + "…"
			}
			return s
		}
	}
	return ""
}

// maxTitles bounds the titles kept for one answer.
const maxTitles = 500

// noteTitles remembers the title of every memo:// address in a tool
// result: any object with a "uri" and a "title", however deep, also when
// the result is JSON carried in a text block. origin, when not empty, is
// the label of the knowledge base the result came from, noted for each
// address that has none yet.
func (r *result) noteTitles(raw json.RawMessage, origin string) {
	if len(raw) == 0 {
		return
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	r.walkTitles(v, origin, 0)
}

func (r *result) walkTitles(v any, origin string, depth int) {
	if depth > 12 {
		return
	}
	switch v := v.(type) {
	case string:
		if t := strings.TrimSpace(v); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
			var inner any
			if json.Unmarshal([]byte(t), &inner) == nil {
				r.walkTitles(inner, origin, depth+1)
			}
		}
	case []any:
		for _, e := range v {
			r.walkTitles(e, origin, depth+1)
		}
	case map[string]any:
		uri, _ := v["uri"].(string)
		title, _ := v["title"].(string)
		if title = strings.TrimSpace(title); strings.HasPrefix(uri, "memo://") && title != "" && len(r.titles) < maxTitles {
			if r.titles == nil {
				r.titles = map[string]string{}
			}
			if _, ok := r.titles[uri]; !ok {
				r.titles[uri] = title
			}
		}
		if origin != "" && strings.HasPrefix(uri, "memo://") && len(r.origins) < maxTitles {
			if r.origins == nil {
				r.origins = map[string]string{}
			}
			if _, ok := r.origins[uri]; !ok {
				r.origins[uri] = origin
			}
		}
		for _, e := range v {
			r.walkTitles(e, origin, depth+1)
		}
	}
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// tail is the last few lines of detail, for an error message.
func tail(detail string) string {
	if detail == "" {
		return ""
	}
	lines := strings.Split(detail, "\n")
	if len(lines) > 5 {
		lines = lines[len(lines)-5:]
	}
	return ": " + strings.Join(lines, " / ")
}

func expand(p, userHome string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok && userHome != "" {
		return filepath.Join(userHome, rest)
	}
	return p
}

func executable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}
