package ask

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/config"
)

// fakeClaude is a script standing in for claude: it records its arguments
// and prints what the test asked for.
func fakeClaude(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestArgsIsolateClaude(t *testing.T) {
	args := Args("/x/mcp.json", "q", Options{})
	for _, want := range [][]string{
		{"-p"}, {"--setting-sources", ""}, {"--strict-mcp-config"}, {"--mcp-config", "/x/mcp.json"},
		{"--disable-slash-commands"}, {"--tools", ""}, {"--no-session-persistence"}, {"--max-turns", "12"},
	} {
		if i := slices.Index(args, want[0]); i < 0 || (len(want) > 1 && (i+1 >= len(args) || args[i+1] != want[1])) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	if args[len(args)-1] != "q" {
		t.Errorf("the prompt must come last: %q", args)
	}
	// Ask only reads: every tool that changes the knowledge base is denied.
	if v, _ := argValue(args, "--allowedTools"); v != "mcp__memors__search,mcp__memors__read,mcp__memors__explore,mcp__memors__status" {
		t.Errorf("--allowedTools = %q", v)
	}
	if v, _ := argValue(args, "--disallowedTools"); v != "mcp__memors__ingest,mcp__memors__remember,mcp__memors__forget,mcp__memors__promote,mcp__memors__inquire,mcp__memors__compact,mcp__memors__submit" {
		t.Errorf("--disallowedTools = %q", v)
	}
	for _, flag := range []string{"--model", "--effort", "--max-budget-usd"} {
		if slices.Contains(args, flag) {
			t.Errorf("default args carry %s: %q", flag, args)
		}
	}
}

func TestArgsFromOptions(t *testing.T) {
	args := Args("/x/mcp.json", "q", Options{Model: "sonnet", Effort: "low", MaxTurns: 5, MaxBudgetUSD: 0.5, Instructions: " -- answer in Polish\n"})
	for _, want := range [][]string{
		{"--model", "sonnet"}, {"--effort", "low"}, {"--max-turns", "5"}, {"--max-budget-usd", "0.5"},
		{"--append-system-prompt=-- answer in Polish"},
		{"--setting-sources", ""}, {"--strict-mcp-config"}, {"--tools", ""}, // still isolated
	} {
		if i := slices.Index(args, want[0]); i < 0 || (len(want) > 1 && (i+1 >= len(args) || args[i+1] != want[1])) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	if args[len(args)-1] != "q" {
		t.Errorf("the prompt must come last: %q", args)
	}
}

func TestEnv(t *testing.T) {
	base := []string{"PATH=/bin", "ANTHROPIC_API_KEY=old", "CLAUDE_CODE_OAUTH_TOKEN=tok", "ANTHROPIC_AUTH_TOKEN=gw", "CLAUDE_CODE_USE_VERTEX=1", "AWS_REGION=us-east-1"}
	if got := Env(base, Options{}); !slices.Equal(got, base) {
		t.Errorf("no sign-in chosen: the environment must pass as it is, got %q", got)
	}
	for _, c := range []struct {
		o    Options
		want []string
	}{
		{Options{Auth: "api_key", Secret: "sk-new"}, []string{"PATH=/bin", "AWS_REGION=us-east-1", "ANTHROPIC_API_KEY=sk-new"}},
		{Options{Auth: "oauth_token", Secret: "oat"}, []string{"PATH=/bin", "AWS_REGION=us-east-1", "CLAUDE_CODE_OAUTH_TOKEN=oat"}},
		{Options{Auth: "bedrock", Env: map[string]string{"AWS_REGION": "eu-central-1", "AWS_PROFILE": "work"}},
			[]string{"PATH=/bin", "AWS_PROFILE=work", "AWS_REGION=eu-central-1", "CLAUDE_CODE_USE_BEDROCK=1"}},
		// The extra environment wins, even over what the sign-in removes.
		{Options{Auth: "foundry", Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "mine"}},
			[]string{"PATH=/bin", "AWS_REGION=us-east-1", "ANTHROPIC_AUTH_TOKEN=mine", "CLAUDE_CODE_USE_FOUNDRY=1"}},
		{Options{Env: map[string]string{"ANTHROPIC_BASE_URL": "https://gw"}}, append(slices.Clone(base), "ANTHROPIC_BASE_URL=https://gw")},
	} {
		if got := Env(base, c.o); !slices.Equal(got, c.want) {
			t.Errorf("Env(%+v)\n got %q\nwant %q", c.o, got, c.want)
		}
	}
}

func TestSecrets(t *testing.T) {
	home := t.TempDir()
	if HasSecret(home, "api_key") || SecretFile(home, "bedrock") != "" || SecretFile(home, "") != "" {
		t.Fatal("a fresh home has no secrets, and only keys and tokens have files")
	}
	for _, bad := range []string{"", "two words", "line\nbreak"} {
		if err := StoreSecret(home, "api_key", bad); err == nil {
			t.Errorf("stored %q", bad)
		}
	}
	if err := StoreSecret(home, "bedrock", "x"); err == nil {
		t.Error("stored a secret for a sign-in that takes none")
	}
	if err := StoreSecret(home, "api_key", "sk-ant-1"); err != nil {
		t.Fatal(err)
	}
	if err := StoreSecret(home, "oauth_token", "oat-1"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(SecretFile(home, "api_key"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v", fi, err)
	}
	// Load hands the secret of the configured sign-in to the runner.
	cfg := `{"claude_binary":"/x/claude","ask":{"auth":"api_key","model":"haiku","effort":"low","max_turns":4,"timeout_seconds":30,"max_budget_usd":0.25,"instructions":"Briefly.","env":{"HTTPS_PROXY":"http://p:1"}}}`
	if err := os.WriteFile(filepath.Join(home, "tray.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if o.Binary != "/x/claude" || o.Auth != "api_key" || o.Secret != "sk-ant-1" || o.Model != "haiku" || o.Effort != "low" || o.MaxTurns != 4 ||
		o.Timeout != 30*time.Second || o.MaxBudgetUSD != 0.25 || o.Instructions != "Briefly." || o.Env["HTTPS_PROXY"] != "http://p:1" {
		t.Errorf("options = %+v", o)
	}
	// Forgetting keeps only the secret in use.
	if err := ForgetSecrets(home, "api_key"); err != nil || !HasSecret(home, "api_key") || HasSecret(home, "oauth_token") {
		t.Errorf("after forgetting the others: %v", err)
	}
	if err := ForgetSecrets(home, ""); err != nil || HasSecret(home, "api_key") {
		t.Errorf("after forgetting all: %v", err)
	}
	if _, err := Load(home); err == nil || !strings.Contains(err.Error(), "enter it in Settings") {
		t.Errorf("a sign-in without its key: %v", err)
	}
	// With no model set, Haiku answers.
	if err := os.WriteFile(filepath.Join(home, "tray.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if o, err := Load(home); err != nil || o.Model != "haiku" {
		t.Errorf("default model: %+v, %v", o, err)
	}
	if o, err := Load(t.TempDir()); err != nil || o.Auth != "" || o.Secret != "" {
		t.Errorf("no tray.json: %+v, %v", o, err)
	}
}

func TestPrompt(t *testing.T) {
	if got := Prompt("q", nil); got != "q" {
		t.Errorf("first question = %q", got)
	}
	got := Prompt("and then?", []Exchange{{Question: "what?", Answer: "this."}})
	for _, want := range []string{"Q: what?", "A: this.", "and then?"} {
		if !strings.Contains(got, want) {
			t.Errorf("follow-up prompt lacks %q:\n%s", want, got)
		}
	}
}

func TestMCPConfig(t *testing.T) {
	tok := filepath.Join(t.TempDir(), "http-token")
	if err := os.WriteFile(tok, []byte("s3cret-s3cret-s3cret-s3cret-s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := MCPConfig(Server{URL: "http://127.0.0.1:8765/", Auth: "token", DefaultTokenFile: tok})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]struct {
			Type, URL string
			Headers   map[string]string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	m := cfg.Servers["memors"]
	if m.Type != "http" || m.URL != "http://127.0.0.1:8765/mcp" || m.Headers["Authorization"] != "Bearer s3cret-s3cret-s3cret-s3cret-s3cret" {
		t.Errorf("config = %s", b)
	}
	if b, err := MCPConfig(Server{URL: "http://127.0.0.1:1", Auth: "none"}); err != nil || strings.Contains(string(b), "headers") {
		t.Errorf("open server config = %s, %v", b, err)
	}
	if _, err := MCPConfig(Server{URL: "https://box:9", MTLS: true}); err != ErrMTLS {
		t.Errorf("mTLS server: err = %v", err)
	}
}

func TestAsk(t *testing.T) {
	log := filepath.Join(t.TempDir(), "args")
	bin := fakeClaude(t, `echo "key=$ANTHROPIC_API_KEY extra=$ASK_EXTRA" > `+log+`
printf '%s\n' "$@" >> `+log+`
cat "$(pwd)/mcp.json" >> `+log+`
echo '{"result":"The answer.","is_error":false,"num_turns":3,"total_cost_usd":0.01}'`)
	r := &Runner{Env: []string{"PATH=" + os.Getenv("PATH"), "ANTHROPIC_API_KEY=inherited"}, Options: func() (Options, error) {
		return Options{Binary: bin, Auth: "api_key", Secret: "sk-chosen", Model: "sonnet", Env: map[string]string{"ASK_EXTRA": "yes"}}, nil
	}}
	a, err := r.Ask(context.Background(), Server{URL: "http://127.0.0.1:8765", Auth: "none"}, "why?", nil, nil)
	if err != nil || a.Text != "The answer." || a.Turns != 3 || a.Cost != 0.01 || !a.CostKnown || a.Auth != "api_key" || a.Model != "sonnet" {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	got, _ := os.ReadFile(log)
	for _, want := range []string{"key=sk-chosen extra=yes\n", "--model\nsonnet\n"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("claude did not see %q:\n%s", want, got)
		}
	}
	if !strings.Contains(string(got), "--strict-mcp-config\n") || !strings.Contains(string(got), `"url":"http://127.0.0.1:8765/mcp"`) || !strings.HasSuffix(strings.TrimSpace(string(got)), `}}}`) {
		t.Errorf("claude saw:\n%s", got)
	}
	if !strings.Contains(string(got), "why?\n") {
		t.Errorf("prompt not passed:\n%s", got)
	}
}

func TestAskErrors(t *testing.T) {
	srv := Server{URL: "http://127.0.0.1:8765"}
	run := func(bin string) *Runner {
		return &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	}
	r := run(fakeClaude(t, `echo '{"result":"Not logged in","is_error":true}'`))
	if _, err := r.Ask(context.Background(), srv, "q", nil, nil); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("is_error: %v", err)
	}
	r = run(fakeClaude(t, `echo "boom" >&2; exit 2`))
	if _, err := r.Ask(context.Background(), srv, "q", nil, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("exit 2: %v", err)
	}
	r = run(filepath.Join(t.TempDir(), "missing"))
	if _, err := r.Ask(context.Background(), srv, "q", nil, nil); err == nil || !strings.Contains(err.Error(), "claude_binary") {
		t.Errorf("missing binary: %v", err)
	}
	// The time limit is the configured one.
	r = &Runner{Options: func() (Options, error) {
		return Options{Binary: fakeClaude(t, `exec sleep 30`), Timeout: 200 * time.Millisecond}, nil
	}}
	if _, err := r.Ask(context.Background(), srv, "q", nil, nil); err == nil || !strings.Contains(err.Error(), "no answer within 200ms") {
		t.Errorf("timeout: %v", err)
	}
	// Options that cannot be read stop the question.
	r = &Runner{Options: func() (Options, error) { return Options{}, os.ErrPermission }}
	if _, err := r.Ask(context.Background(), srv, "q", nil, nil); err != os.ErrPermission {
		t.Errorf("unreadable options: %v", err)
	}
}

// claude's stream is followed as it arrives: tool calls and text are
// reported, titles are gathered from tool results, and the result line is
// the answer.
func TestAskStream(t *testing.T) {
	bin := fakeClaude(t, `cat <<'END'
{"type":"system","subtype":"init"}
{"type":"stream_event","event":{"type":"message_start"}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Let me look."}}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Let me look."}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__memors__search","input":{"query":"cache  ttl","limit":5}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"{\"hits\":[{\"uri\":\"memo://chunk/7\",\"title\":\"Cache TTL\"}]}"}]}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__memors__read","input":{"uri":"memo://doc/3"}}]}}
{"type":"user","message":{"content":"plain"},"tool_use_result":{"uri":"memo://doc/3","title":"Caching guide"}}
{"type":"stream_event","event":{"type":"message_start"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Whole, with no pieces."}]}}
{"type":"result","result":"Set it to 60s (memo://chunk/7).","is_error":false,"num_turns":3,"total_cost_usd":0.02}
END`)
	r := &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	var events []Event
	a, err := r.Ask(context.Background(), Server{URL: "http://127.0.0.1:8765"}, "ttl?", nil, func(e Event) { events = append(events, e) })
	if err != nil || a.Text != "Set it to 60s (memo://chunk/7)." || a.Turns != 3 {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	want := []Event{{Text: "Let me look."}, {Tool: "search", Detail: "cache ttl"}, {Tool: "read", Detail: "memo://doc/3"}, {Text: "Whole, with no pieces."}}
	if !slices.Equal(events, want) {
		t.Errorf("events = %+v", events)
	}
	if a.Titles["memo://chunk/7"] != "Cache TTL" || a.Titles["memo://doc/3"] != "Caching guide" {
		t.Errorf("titles = %v", a.Titles)
	}
}

// Cancelling stops claude, and says so.
func TestAskStopped(t *testing.T) {
	bin := fakeClaude(t, `echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__memors__status","input":{}}]}}'
exec sleep 30`)
	r := &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	ctx, cancel := context.WithCancel(context.Background())
	started := time.Now()
	_, err := r.Ask(ctx, Server{URL: "http://127.0.0.1:8765"}, "q", nil, func(Event) { cancel() })
	if err != ErrStopped || time.Since(started) > 10*time.Second {
		t.Errorf("stopped: %v after %s", err, time.Since(started))
	}
}

// What a run was (cost, tokens, models) is reported for a question claude
// refused as well; a run that was cut short reports no cost.
func TestAskRunDetails(t *testing.T) {
	bin := fakeClaude(t, `echo '{"type":"result","result":"Out of budget.","is_error":true,"num_turns":2,"total_cost_usd":0.5,"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":300,"cache_creation_input_tokens":40,"output_tokens_details":{"thinking_tokens":7}},"modelUsage":{"claude-b":{"inputTokens":4,"outputTokens":5,"cacheReadInputTokens":300,"cacheCreationInputTokens":40,"costUSD":0.4},"claude-a":{"inputTokens":6,"outputTokens":15}},"duration_api_ms":1222,"session_id":"s-1","subtype":"error_max_budget_usd"}'`)
	r := &Runner{Options: func() (Options, error) {
		return Options{Binary: bin, Model: "haiku", Effort: "low", MaxBudgetUSD: 0.5, Instructions: " Be brief. "}, nil
	}}
	a, err := r.Ask(context.Background(), Server{URL: "http://127.0.0.1:8765"}, "q", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Out of budget.") {
		t.Fatalf("err = %v", err)
	}
	if a.Text != "" || !a.CostKnown || a.Cost != 0.5 || a.Turns != 2 ||
		a.Usage != (Usage{Input: 10, Output: 20, CacheRead: 300, CacheWrite: 40, Details: OutputDetails{Thinking: 7}}) ||
		!slices.Equal(a.Models, []string{"claude-a", "claude-b"}) || a.Model != "haiku" || a.Effort != "low" || a.Took <= 0 ||
		a.APITook != 1222*time.Millisecond || a.SessionID != "s-1" || a.StopReason != "error_max_budget_usd" ||
		a.MaxTurns != config.DefaultAskTurns || a.Timeout != config.DefaultAskTimeout*time.Second || a.MaxBudgetUSD != 0.5 || !a.Instructions {
		t.Errorf("run = %+v", a)
	}
	if len(a.PerModel) != 2 || a.PerModel[0].Model != "claude-a" || a.PerModel[0].Output != 15 || a.PerModel[0].Cost != nil ||
		a.PerModel[1].Model != "claude-b" || a.PerModel[1].CacheRead != 300 || a.PerModel[1].Cost == nil || *a.PerModel[1].Cost != 0.4 {
		t.Errorf("per model = %+v", a.PerModel)
	}
	bin = fakeClaude(t, `echo 'not json'; exit 3`)
	r = &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	if a, err = r.Ask(context.Background(), Server{URL: "http://127.0.0.1:8765"}, "q", nil, nil); err == nil || a.CostKnown || a.Took <= 0 {
		t.Errorf("a failed run = %+v, %v", a, err)
	}
}

func TestSummaryPrompt(t *testing.T) {
	history := []Exchange{{Question: "what?", Answer: "this, see memo://doc/1."}, {Question: "why?", Answer: "because."}}
	compact := SummaryPrompt(Summary{}, history)
	for _, want := range []string{"Q: what?", "A: this, see memo://doc/1.", "Q: why?", `"Still open"`} {
		if !strings.Contains(compact, want) {
			t.Errorf("compact prompt lacks %q:\n%s", want, compact)
		}
	}
	if strings.Contains(compact, "thesis") || strings.Contains(compact, "What the reader asks") {
		t.Errorf("compact prompt:\n%s", compact)
	}
	article := SummaryPrompt(Summary{Style: Article, Details: "  For the board.  "}, history)
	for _, want := range []string{"Q: what?", "thesis", "prove it", "What the reader asks", "\nFor the board."} {
		if !strings.Contains(article, want) {
			t.Errorf("article prompt lacks %q:\n%s", want, article)
		}
	}
	if strings.Contains(article, `"Still open"`) {
		t.Errorf("article prompt:\n%s", article)
	}
	// A revision carries the earlier write-up and says how to change it.
	revise := SummaryPrompt(Summary{Style: Article, Details: "Shorter.", Revise: true, Previous: "  # Old\n\nThe old one.  "}, history)
	for _, want := range []string{"Q: what?", "thesis", "Revise that write-up", "<<<\n# Old\n\nThe old one.\n>>>", "How the reader wants it revised", "\nShorter."} {
		if !strings.Contains(revise, want) {
			t.Errorf("revision prompt lacks %q:\n%s", want, revise)
		}
	}
	if plain := SummaryPrompt(Summary{Revise: true, Previous: "# Old"}, history); !strings.Contains(plain, "clearer and tighter") || strings.Contains(plain, "How the reader") {
		t.Errorf("revision without instructions:\n%s", plain)
	}
	if got := (Summary{Previous: "# Old"}).Normal(); got.Previous != "" {
		t.Errorf("an earlier write-up is kept without Revise: %+v", got)
	}
	// An unknown style is the compact one; long details are cut at a rune.
	if got := (Summary{Style: "poem", Details: strings.Repeat("ż", MaxSummaryDetails)}).Normal(); got.Style != Compact || len(got.Details) != MaxSummaryDetails {
		t.Errorf("normal = %s, %d bytes of details", got.Style, len(got.Details))
	}
}

// A write-up runs claude as isolated as a question does, and without the
// knowledge base's MCP server: with no tools at all.
func TestSummarize(t *testing.T) {
	args := SummaryArgs("p", Options{Model: "sonnet", Instructions: "In Polish."})
	for _, want := range [][]string{
		{"-p"}, {"--setting-sources", ""}, {"--strict-mcp-config"}, {"--disable-slash-commands"}, {"--tools", ""}, {"--no-session-persistence"},
		{"--system-prompt", SummarySystemPrompt}, {"--model", "sonnet"}, {"--append-system-prompt=In Polish."},
	} {
		if i := slices.Index(args, want[0]); i < 0 || (len(want) > 1 && (i+1 >= len(args) || args[i+1] != want[1])) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	if slices.Contains(args, "--mcp-config") || slices.Contains(args, "--allowedTools") || args[len(args)-1] != "p" {
		t.Errorf("args = %q", args)
	}

	log := filepath.Join(t.TempDir(), "args")
	bin := fakeClaude(t, `printf '%s\n' "$@" > `+log+`
ls >> `+log+`
echo '{"result":"# The write-up","is_error":false,"num_turns":1,"total_cost_usd":0.02}'`)
	r := &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	a, err := r.Summarize(context.Background(), Summary{Style: Article, Details: "For the board."}, []Exchange{{Question: "what?", Answer: "this."}}, nil)
	if err != nil || a.Text != "# The write-up" || a.Turns != 1 || a.Cost != 0.02 {
		t.Fatalf("summary = %+v, %v", a, err)
	}
	got, _ := os.ReadFile(log)
	for _, want := range []string{"--strict-mcp-config\n", "Q: what?\nA: this.", "thesis", "For the board."} {
		if !strings.Contains(string(got), want) {
			t.Errorf("claude did not see %q:\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "mcp.json") || strings.Contains(string(got), "--mcp-config") {
		t.Errorf("claude got an MCP configuration:\n%s", got)
	}
	if _, err := r.Summarize(context.Background(), Summary{}, nil, nil); err == nil {
		t.Error("summarized an empty conversation")
	}
}

// A job gets the tools it names and no other: the rest of the server's
// tools are denied by name, and promote and forget whatever it names.
func TestJobArgsNarrowTheTools(t *testing.T) {
	j := Job{System: "write pages", Prompt: "go", Tools: []string{"compact", "submit", "read", "search", "promote", "forget", "bash", "submit"}}
	args := JobArgs("/x/mcp.json", j, Options{Model: "sonnet", MaxTurns: 60, MaxBudgetUSD: 2})
	for _, want := range [][]string{
		{"--allowedTools", "mcp__memors__search,mcp__memors__read,mcp__memors__compact,mcp__memors__submit"},
		{"--disallowedTools", "mcp__memors__ingest,mcp__memors__remember,mcp__memors__forget,mcp__memors__promote,mcp__memors__explore,mcp__memors__inquire,mcp__memors__status"},
		{"--system-prompt", "write pages"}, {"--model", "sonnet"}, {"--max-turns", "60"}, {"--max-budget-usd", "2"},
		{"--setting-sources", ""}, {"--strict-mcp-config"}, {"--tools", ""}, {"--disable-slash-commands"}, // isolated as Ask is
	} {
		if i := slices.Index(args, want[0]); i < 0 || (len(want) > 1 && (i+1 >= len(args) || args[i+1] != want[1])) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	if args[len(args)-1] != "go" {
		t.Errorf("the prompt must come last: %q", args)
	}
	if slices.Contains(args, "mcp__memors__*") {
		t.Errorf("a job got every tool: %q", args)
	}
	// Every tool of the server is on exactly one of the two lists.
	allow := strings.Split(args[slices.Index(args, "--allowedTools")+1], ",")
	deny := strings.Split(args[slices.Index(args, "--disallowedTools")+1], ",")
	if len(allow)+len(deny) != len(MemorsTools) {
		t.Errorf("allow %q and deny %q do not cover %q", allow, deny, MemorsTools)
	}
	// A job that names nothing can call nothing.
	none := JobArgs("/x/mcp.json", Job{Prompt: "go"}, Options{Model: "sonnet"})
	if got := none[slices.Index(none, "--allowedTools")+1]; got != "" {
		t.Errorf("a job with no tools is allowed %q", got)
	}
}

// Job runs claude with the job's own model and limits, signed in as Ask.
func TestJob(t *testing.T) {
	dir := t.TempDir()
	bin := fakeClaude(t, `printf '%s\n' "$@" > "`+dir+`/args"
echo "$ANTHROPIC_API_KEY" > "`+dir+`/key"
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__memors__submit","input":{"item_id":"7","title":"Quorum"}}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"Wrote 1 page.","num_turns":4,"total_cost_usd":0.25}'
`)
	r := &Runner{Env: []string{"PATH=" + os.Getenv("PATH")}, Options: func() (Options, error) {
		return Options{Binary: bin, Auth: "api_key", Secret: "sk-ask", Model: "haiku", MaxTurns: 12, MaxBudgetUSD: 0.1, Instructions: "ask only"}, nil
	}}
	var events []Event
	a, err := r.Job(context.Background(), Server{URL: "http://127.0.0.1:8765"},
		Job{Name: "compact", System: "write pages", Prompt: "go", Tools: []string{"compact", "submit"}, Model: "sonnet", MaxTurns: 60, Timeout: time.Minute, MaxBudgetUSD: 2},
		func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if a.Text != "Wrote 1 page." || !a.CostKnown || a.Cost != 0.25 || a.Model != "sonnet" || a.MaxTurns != 60 || a.MaxBudgetUSD != 2 || a.Instructions {
		t.Errorf("answer = %+v", a)
	}
	if len(events) != 1 || events[0].Tool != "submit" || events[0].Detail != "Quorum" {
		t.Errorf("events = %+v", events)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{"--model\nsonnet\n", "--max-turns\n60\n", "--max-budget-usd\n2\n", "--allowedTools\nmcp__memors__compact,mcp__memors__submit\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("claude was not run with %q:\n%s", want, args)
		}
	}
	if strings.Contains(string(args), "ask only") || strings.Contains(string(args), "haiku") {
		t.Errorf("the job ran with Ask's model or instructions:\n%s", args)
	}
	if key, _ := os.ReadFile(filepath.Join(dir, "key")); strings.TrimSpace(string(key)) != "sk-ask" {
		t.Errorf("the job did not sign in as Ask does: %q", key)
	}
	if _, err := r.Job(context.Background(), Server{URL: "http://x"}, Job{Prompt: "go"}, nil); err == nil {
		t.Error("a job without a model ran")
	}
}
