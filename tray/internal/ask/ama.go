package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Ask Me Anything: a question that is not tied to one knowledge base. It
// goes to any mix of sources: several knowledge bases at once, the web, or
// none, when the model answers from what it knows. Claude runs as isolated
// as for Ask, and the knowledge bases' tools are the read-only ones.

// WebSource is the Source of an event from a web tool.
const WebSource = "web"

// AMATools are the tools of a knowledge base that Ask Me Anything may
// call: those that only read.
var AMATools = []string{"search", "read", "explore", "status"}

// webTools are Claude Code's built-in tools for the web.
var webTools = []string{"WebSearch", "WebFetch"}

// NamedServer is one knowledge base a question goes to.
type NamedServer struct {
	Key    string // the server's key in the menu; events and origins name it
	Label  string // what the knowledge base is called, for the prompt
	Server Server
}

// Sources are where a question may look: the knowledge bases, and the web.
// With none, the model answers alone.
type Sources struct {
	KBs []NamedServer
	Web bool
}

// None reports whether the model answers alone.
func (s Sources) None() bool { return len(s.KBs) == 0 && !s.Web }

// mcpName is the MCP server name of the i-th knowledge base: short and
// safe, since it becomes part of every tool's name.
func mcpName(i int) string { return fmt.Sprintf("kb%d", i+1) }

// MCPConfigMulti is the --mcp-config content for the knowledge bases of a
// question, named kb1, kb2, ... in order; nil when there are none.
func MCPConfigMulti(kbs []NamedServer) ([]byte, error) {
	if len(kbs) == 0 {
		return nil, nil
	}
	servers := map[string]any{}
	for i, kb := range kbs {
		entry, err := mcpEntry(kb.Server)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", kb.Label, err)
		}
		servers[mcpName(i)] = entry
	}
	return json.Marshal(map[string]any{"mcpServers": servers})
}

// AMAArgs is the command line (after the executable) of a question to src,
// with the MCP configuration of its knowledge bases at mcpConfig.
func AMAArgs(mcpConfig string, src Sources, prompt string, o Options) []string {
	var allow, deny []string
	for i := range src.KBs {
		prefix := "mcp__" + mcpName(i) + "__"
		for _, t := range MemorsTools {
			if slices.Contains(AMATools, t) {
				allow = append(allow, prefix+t)
			} else {
				deny = append(deny, prefix+t)
			}
		}
	}
	builtins := ""
	if src.Web {
		builtins = strings.Join(webTools, ",")
		allow = append(allow, webTools...)
	}
	var extra []string
	if len(src.KBs) > 0 {
		extra = append(extra, "--mcp-config", mcpConfig)
	}
	if len(allow) > 0 {
		extra = append(extra, "--allowedTools", strings.Join(allow, ","))
	}
	if len(deny) > 0 {
		extra = append(extra, "--disallowedTools", strings.Join(deny, ","))
	}
	return build(AMASystemPrompt(src), builtins, extra, prompt, o)
}

// AMASystemPrompt tells claude what it is for, for the sources it has.
func AMASystemPrompt(src Sources) string {
	var b strings.Builder
	b.WriteString(`You answer any question a person asks. Be concise and concrete. ` +
		`Write Markdown: short paragraphs, and a list, a table or a code block where it makes the answer easier to read.`)
	if src.None() {
		b.WriteString(` You have no tools: answer from what you know. ` +
			`Say plainly when you are unsure, and when the answer may have changed since your knowledge ends.`)
		return b.String()
	}
	if len(src.KBs) > 0 {
		b.WriteString("\n\nYou have these knowledge bases, each served by its own MCP server:")
		for i, kb := range src.KBs {
			fmt.Fprintf(&b, "\n- %q: the knowledge base %q", mcpName(i), kb.Label)
		}
		b.WriteString("\nLook in them first with their tools (search, explore, read, status) whenever the question may concern what they hold, " +
			"and prefer what they say. Cite them: after a statement from a knowledge base, give the memo:// address it comes from, " +
			"exactly as the tools returned it, so the reader can open it.")
	}
	if src.Web {
		b.WriteString("\n\nYou can search the web (WebSearch) and read pages (WebFetch). Use them for anything recent or that you are not sure of. " +
			"Cite the web: after a statement from a page, give its URL as a Markdown link. Say how recent a page is when it matters.")
	}
	b.WriteString("\n\nWhen these sources have nothing on the question, you may answer from what you know, but say that you do.")
	return b.String()
}

// AskAny runs one question against the sources in src, as Ask runs one
// against a knowledge base: progress is called for each thing claude does,
// each event from a knowledge base or the web naming it as Source, and
// cancelling ctx stops it (ErrStopped). Answer.Origins names the knowledge
// base each memo:// address came from.
func (r *Runner) AskAny(ctx context.Context, src Sources, question string, history []Exchange, progress func(Event)) (Answer, error) {
	o, bin, err := r.prepare()
	if err != nil {
		return Answer{}, err
	}
	cfg, err := MCPConfigMulti(src.KBs)
	if err != nil {
		return Answer{}, err
	}
	labels := map[string]string{} // MCP server name to the knowledge base's key
	for i, kb := range src.KBs {
		labels[mcpName(i)] = kb.Key
	}
	return r.runWith(ctx, o, bin, "ama "+describeSources(src), cfg, labels, func(cfgPath string) []string {
		return AMAArgs(cfgPath, src, Prompt(question, history), o)
	}, progress)
}

// describeSources names the sources, for the log.
func describeSources(src Sources) string {
	var parts []string
	for _, kb := range src.KBs {
		parts = append(parts, kb.Label)
	}
	if src.Web {
		parts = append(parts, WebSource)
	}
	if len(parts) == 0 {
		return "(model only)"
	}
	return strings.Join(parts, "+")
}

// toolName is the bare name of a tool claude called, and the source it
// went to when labels names its MCP server (or it is a web tool and labels
// is set): "mcp__kb1__search" is search in the knowledge base kb1 names.
func toolName(name string, labels map[string]string) (tool, source string) {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if srv, t, ok := strings.Cut(rest, "__"); ok {
			return t, labels[srv]
		}
		return rest, ""
	}
	if labels != nil && slices.Contains(webTools, name) {
		return name, WebSource
	}
	return name, ""
}
