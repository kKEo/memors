package ask

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func twoKBs() []NamedServer {
	return []NamedServer{
		{Key: "http://127.0.0.1:8765", Label: "work", Server: Server{URL: "http://127.0.0.1:8765"}},
		{Key: "http://127.0.0.1:8766", Label: "home", Server: Server{URL: "http://127.0.0.1:8766/"}},
	}
}

// argValue is the value after flag in args, and whether the flag is there.
func argValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// Model only: no MCP servers and no tools at all, still isolated.
func TestAMAArgsModelOnly(t *testing.T) {
	args := AMAArgs("", Sources{}, "q", Options{})
	if v, ok := argValue(args, "--tools"); !ok || v != "" {
		t.Errorf("--tools = %q, %v", v, ok)
	}
	for _, flag := range []string{"--mcp-config", "--allowedTools", "--disallowedTools"} {
		if slices.Contains(args, flag) {
			t.Errorf("model-only args carry %s: %q", flag, args)
		}
	}
	for _, flag := range []string{"--setting-sources", "--strict-mcp-config", "--disable-slash-commands", "--no-session-persistence"} {
		if !slices.Contains(args, flag) {
			t.Errorf("args lack %s: %q", flag, args)
		}
	}
	if args[len(args)-1] != "q" {
		t.Errorf("the prompt must come last: %q", args)
	}
}

// Knowledge bases get their read-only tools by name; every other tool of
// theirs is denied, and no built-in tool is offered.
func TestAMAArgsKnowledgeBases(t *testing.T) {
	args := AMAArgs("/x/mcp.json", Sources{KBs: twoKBs()}, "q", Options{})
	if v, _ := argValue(args, "--mcp-config"); v != "/x/mcp.json" {
		t.Errorf("--mcp-config = %q", v)
	}
	if v, _ := argValue(args, "--tools"); v != "" {
		t.Errorf("--tools = %q", v)
	}
	allow, _ := argValue(args, "--allowedTools")
	deny, _ := argValue(args, "--disallowedTools")
	for _, kb := range []string{"kb1", "kb2"} {
		for _, tool := range AMATools {
			if !slices.Contains(strings.Split(allow, ","), "mcp__"+kb+"__"+tool) {
				t.Errorf("%s %s not allowed: %s", kb, tool, allow)
			}
		}
		for _, tool := range []string{"ingest", "remember", "forget", "promote", "compact", "submit"} {
			if !slices.Contains(strings.Split(deny, ","), "mcp__"+kb+"__"+tool) {
				t.Errorf("%s %s not denied: %s", kb, tool, deny)
			}
		}
	}
	if strings.Contains(allow, "Web") {
		t.Errorf("web tools allowed without the web: %s", allow)
	}
}

// The web adds Claude Code's web tools, and only those.
func TestAMAArgsWeb(t *testing.T) {
	args := AMAArgs("/x/mcp.json", Sources{KBs: twoKBs()[:1], Web: true}, "q", Options{})
	if v, _ := argValue(args, "--tools"); v != "WebSearch,WebFetch" {
		t.Errorf("--tools = %q", v)
	}
	allow, _ := argValue(args, "--allowedTools")
	for _, want := range []string{"WebSearch", "WebFetch", "mcp__kb1__search"} {
		if !slices.Contains(strings.Split(allow, ","), want) {
			t.Errorf("%s not allowed: %s", want, allow)
		}
	}
	webOnly := AMAArgs("", Sources{Web: true}, "q", Options{})
	if slices.Contains(webOnly, "--mcp-config") || slices.Contains(webOnly, "--disallowedTools") {
		t.Errorf("web-only args attach MCP: %q", webOnly)
	}
}

func TestAMASystemPrompt(t *testing.T) {
	none := AMASystemPrompt(Sources{})
	if !strings.Contains(none, "no tools") || strings.Contains(none, "memo://") || strings.Contains(none, "WebSearch") {
		t.Errorf("model-only prompt: %s", none)
	}
	kbs := AMASystemPrompt(Sources{KBs: twoKBs()})
	for _, want := range []string{`"kb1": the knowledge base "work"`, `"kb2": the knowledge base "home"`, "memo://", "say that you do"} {
		if !strings.Contains(kbs, want) {
			t.Errorf("knowledge-base prompt lacks %q: %s", want, kbs)
		}
	}
	if strings.Contains(kbs, "WebSearch") {
		t.Errorf("knowledge-base prompt mentions the web: %s", kbs)
	}
	web := AMASystemPrompt(Sources{Web: true})
	if !strings.Contains(web, "WebSearch") || strings.Contains(web, "memo://") {
		t.Errorf("web prompt: %s", web)
	}
}

func TestMCPConfigMulti(t *testing.T) {
	if cfg, err := MCPConfigMulti(nil); cfg != nil || err != nil {
		t.Errorf("no knowledge bases: %s, %v", cfg, err)
	}
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "tok")
	if err := os.WriteFile(tokFile, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbs := twoKBs()
	kbs[1].Server.Auth, kbs[1].Server.TokenFile = "token", tokFile
	raw, err := MCPConfigMulti(kbs)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MCPServers["kb1"].URL != "http://127.0.0.1:8765/mcp" || cfg.MCPServers["kb2"].URL != "http://127.0.0.1:8766/mcp" {
		t.Errorf("urls: %s", raw)
	}
	if cfg.MCPServers["kb1"].Headers != nil || cfg.MCPServers["kb2"].Headers["Authorization"] != "Bearer 0123456789abcdef0123456789abcdef" {
		t.Errorf("headers: %s", raw)
	}
	kbs[0].Server.MTLS = true
	if _, err := MCPConfigMulti(kbs); !errors.Is(err, ErrMTLS) || !strings.Contains(err.Error(), "work") {
		t.Errorf("mTLS: %v", err)
	}
}

// Events name the knowledge base or the web they went to, and each memo://
// address is traced to the knowledge base whose tool returned it, also
// when two of them return the same address.
func TestAskAnyStream(t *testing.T) {
	bin := fakeClaude(t, `cat <<'END'
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__kb2__search","input":{"query":"ttl"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"{\"hits\":[{\"uri\":\"memo://chunk/7\",\"title\":\"Home TTL\"}]}"}]}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"mcp__kb1__search","input":{"query":"ttl"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"{\"hits\":[{\"uri\":\"memo://chunk/7\",\"title\":\"Work TTL\"},{\"uri\":\"memo://doc/9\",\"title\":\"Work guide\"}]}"}]}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t3","name":"WebSearch","input":{"query":"ttl rfc"}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t4","name":"WebFetch","input":{"url":"https://example.com/ttl","prompt":"what"}}]}}
{"type":"result","result":"60s (memo://chunk/7, memo://doc/9, https://example.com/ttl).","is_error":false,"num_turns":4}
END
printf '%s\n' "$@" > "$0.args"`)
	r := &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	var events []Event
	a, err := r.AskAny(context.Background(), Sources{KBs: twoKBs(), Web: true}, "ttl?", nil, func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{Tool: "search", Detail: "ttl", Source: "http://127.0.0.1:8766"},
		{Tool: "search", Detail: "ttl", Source: "http://127.0.0.1:8765"},
		{Tool: "WebSearch", Detail: "ttl rfc", Source: WebSource},
		{Tool: "WebFetch", Detail: "https://example.com/ttl", Source: WebSource},
	}
	if !slices.Equal(events, want) {
		t.Errorf("events = %+v", events)
	}
	if a.Origins["memo://chunk/7"] != "http://127.0.0.1:8766" || a.Origins["memo://doc/9"] != "http://127.0.0.1:8765" {
		t.Errorf("origins = %v (the first knowledge base to return an address keeps it)", a.Origins)
	}
	if a.Titles["memo://doc/9"] != "Work guide" {
		t.Errorf("titles = %v", a.Titles)
	}
	args, err := os.ReadFile(bin + ".args")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "WebSearch,WebFetch") || !strings.Contains(string(args), "mcp__kb2__read") {
		t.Errorf("args: %s", args)
	}
}

// A single-server Ask is unchanged: no sources, no origins.
func TestAskHasNoOrigins(t *testing.T) {
	bin := fakeClaude(t, `cat <<'END'
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__memors__search","input":{"query":"ttl"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"{\"uri\":\"memo://chunk/7\",\"title\":\"TTL\"}"}]}]}}
{"type":"result","result":"60s.","is_error":false,"num_turns":2}
END`)
	r := &Runner{Options: func() (Options, error) { return Options{Binary: bin}, nil }}
	var events []Event
	a, err := r.Ask(context.Background(), Server{URL: "http://127.0.0.1:8765"}, "q", nil, func(e Event) { events = append(events, e) })
	if err != nil || a.Origins != nil || a.Titles["memo://chunk/7"] != "TTL" {
		t.Fatalf("answer = %+v, %v", a, err)
	}
	if !slices.Equal(events, []Event{{Tool: "search", Detail: "ttl"}}) {
		t.Errorf("events = %+v", events)
	}
}
