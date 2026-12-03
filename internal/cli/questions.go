package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/kKEo/memors/internal/compact"
	"github.com/kKEo/memors/internal/kb"
)

// runExpert registers the clients that are told about open questions. Only
// this command writes the list: who can reach the sources is for a person to
// say, not for a client to claim.
func runExpert(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const usage = "usage: memors-mcp expert add --ns <name> --actor <client name> [--library <l>] [--sources \"<what it can reach>\"] | ls [--ns <name>] [--json] | remove --ns <name> --actor <client name> [--library <l>]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("expert "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace the expert answers for")
	library := fs.String("library", "", "only questions about this library (default: the whole namespace)")
	actor := fs.String("actor", "", "the client's name, as the Live page and the call log show it (claude-code, codex, …)")
	sources := fs.String("sources", "", "what the client can reach, in a few words; shown with each question")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseInterspersed(fs, rest); err != nil {
		return err
	}
	switch sub {
	case "add":
		if *ns == "" || *actor == "" {
			return errors.New(usage)
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		e, err := store.AddExpert(ctx, *ns, *library, *actor, *sources, "cli", kb.ChannelCLI)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s is told about open questions in %s\n", e.Actor, expertArea(*e))
		return nil
	case "remove", "rm":
		if *ns == "" || *actor == "" {
			return errors.New(usage)
		}
		store, closeFn, err := openStore(ctx, stderr, kb.Options{NoCreate: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		if err := store.RemoveExpert(ctx, *ns, *library, *actor, "cli", kb.ChannelCLI); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s is no longer an expert for %s\n", *actor, expertArea(kb.Expert{Namespace: *ns, Library: *library}))
		return nil
	case "ls", "list":
		store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
		if err != nil {
			return err
		}
		defer closeFn()
		list, err := store.ListExperts(ctx, *ns)
		if err != nil {
			return err
		}
		if *asJSON {
			if list == nil {
				list = []kb.Expert{}
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(list)
		}
		if len(list) == 0 {
			fmt.Fprintln(stdout, "(no experts registered)")
			return nil
		}
		for _, e := range list {
			fmt.Fprintf(stdout, "%-20s %-30s %s\n", e.Actor, expertArea(e), e.Sources)
		}
		return nil
	default:
		return fmt.Errorf("unknown expert subcommand %q\n%s", sub, usage)
	}
}

func expertArea(e kb.Expert) string {
	if e.Library != "" {
		return e.Namespace + " (" + e.Library + ")"
	}
	return e.Namespace
}

// questionOut is one question as `questions` prints it.
type questionOut struct {
	ID        string                  `json:"id"`
	Namespace string                  `json:"namespace"`
	State     string                  `json:"state"`
	ForActor  bool                    `json:"for_actor"`
	Question  compact.QuestionPayload `json:"question"`
	Result    json.RawMessage         `json:"result,omitempty"`
}

// runQuestions lists what was asked for and not found.
func runQuestions(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("questions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "", "namespace (default: all)")
	state := fs.String("state", "open", "open|done|skipped|all")
	forActor := fs.String("for", "", "only questions this client is a registered expert for")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 1 || (len(positional) == 1 && positional[0] != "ls") {
		return errors.New("usage: memors-mcp questions [ls] [--ns <name>] [--state open|done|skipped|all] [--for <client name>] [--json]")
	}
	if *state == "all" {
		*state = ""
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{ReadOnly: true}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	items, _, err := compact.Questions(ctx, store, *ns, *state, *forActor)
	if err != nil {
		return err
	}
	out := []questionOut{}
	for _, w := range items {
		var p compact.QuestionPayload
		if err := json.Unmarshal(w.Payload, &p); err != nil {
			return err
		}
		if *forActor != "" && !p.ForYou {
			continue
		}
		out = append(out, questionOut{ID: w.ID, Namespace: w.Namespace, State: w.State, ForActor: p.ForYou, Question: p, Result: w.Result})
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if len(out) == 0 {
		fmt.Fprintln(stdout, "(no questions)")
		return nil
	}
	for _, q := range out {
		var experts []string
		for _, e := range q.Question.Experts {
			experts = append(experts, e.Actor)
		}
		to := "nobody registered"
		if len(experts) > 0 {
			to = "for " + strings.Join(experts, ", ")
		}
		fmt.Fprintf(stdout, "%s  %-7s %-12s asked %d×  %s  (%s)\n", q.ID, q.State, q.Namespace, q.Question.Asks, q.Question.Question, to)
		if q.State == "done" {
			var a struct {
				Answer []string `json:"answer"`
			}
			if json.Unmarshal(q.Result, &a) == nil && len(a.Answer) > 0 {
				fmt.Fprintf(stdout, "    answer: %s\n", strings.Join(a.Answer, ", "))
			}
		}
	}
	if *state == "open" {
		fmt.Fprintln(stdout, "next: add the answer to the knowledge base, then memors-mcp submit <id> --answer <memo://..>[,<memo://..>]   or --skip --reason \"…\"")
	}
	return nil
}

// runInquire records a question from the command line.
func runInquire(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("inquire", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("ns", "default", "namespace the answer belongs on")
	why := fs.String("context", "", "what it is needed for")
	library := fs.String("library", "", "the library the question is about")
	version := fs.String("version", "", "the version the answer must hold for")
	about := fs.String("about", "", "comma-separated names the question is about")
	tried := fs.String("tried", "", "comma-separated searches that found nothing")
	reopen := fs.Bool("reopen", false, "ask again although it was answered before")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: memors-mcp inquire \"<question>\" [--ns <name>] [--context <why>] [--library <l>] [--version <v>] [--about a,b] [--tried \"q1,q2\"] [--reopen]")
	}
	store, closeFn, err := openStore(ctx, stderr, kb.Options{}, nil)
	if err != nil {
		return err
	}
	defer closeFn()
	res, err := compact.Inquire(ctx, store, compact.InquireInput{Namespace: *ns, Question: positional[0], Context: *why,
		Scope: &compact.QuestionScope{Library: *library, Version: *version}, About: splitCSV(*about), Tried: splitCSV(*tried),
		Reopen: *reopen, Actor: "cli", Channel: kb.ChannelCLI})
	if err != nil {
		return err
	}
	if len(res.Answered) > 0 {
		fmt.Fprintf(stdout, "answered before: %s (use --reopen to ask again)\n", strings.Join(res.Answered, ", "))
		return nil
	}
	if res.Created {
		fmt.Fprintf(stdout, "recorded question %s\n", res.Item.ID)
	} else {
		fmt.Fprintf(stdout, "already open as %s; asked %d times now\n", res.Item.ID, res.Asks)
	}
	if len(res.Experts) == 0 {
		fmt.Fprintf(stdout, "nobody is registered as an expert for %s: memors-mcp expert add --ns %s --actor <client name>\n", *ns, *ns)
	}
	return nil
}
