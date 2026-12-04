package setup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kKEo/memors/tray/internal/kbcli"
	"github.com/kKEo/memors/tray/internal/menu"
)

// reviewHarness is a tidyHarness with one item of each kind a person
// decides, and facts an agent recorded.
func reviewHarness(t *testing.T) (*harness, *fakeKB) {
	t.Helper()
	h, kb := tidyHarness(t)
	h.s.d.Ask = (&fakeAsker{}).Ask // links that open a memory need the Ask page's route
	item := func(id, kind string, payload any) kbcli.Item {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return kbcli.Item{ID: id, Namespace: "default", Kind: kind, Payload: b}
	}
	kb.listing = kbcli.Listing{
		Items: []kbcli.Item{
			item("c1", "conflict", map[string]any{
				"subject": map[string]any{"canonical": "default deadline"},
				"a":       map[string]any{"uri": "memo://fact/aaa", "statement": "The default deadline is 5 seconds.", "trust": "agent", "evidence_uri": "memo://chunk/1", "recorded_at": time.Now().Add(-48 * time.Hour)},
				"b":       map[string]any{"uri": "memo://fact/bbb", "statement": "The default deadline is 30 seconds.", "trust": "user", "recorded_at": time.Now().Add(-time.Hour)},
				"reason":  "both are live and say different things",
				"rule":    "memo://fact/bbb (trust user over agent)",
			}),
			item("m1", "merge", map[string]any{"candidate": map[string]any{
				"a": map[string]any{"canonical": "Postgres", "type": "name"}, "b": map[string]any{"canonical": "PostgreSQL", "type": "name"}, "score": 0.91, "reason": "one is a prefix of the other"}}),
			item("d1", "duplicate", map[string]any{
				"a": map[string]any{"uri": "memo://chunk/7", "title": "Runbook", "text": "Restart the <worker> first."},
				"b": map[string]any{"uri": "memo://chunk/9", "title": "Runbook copy", "text": "Restart the worker first!"}, "jaccard": 0.8}),
			item("p1", "page", map[string]any{}), // not a decision
		},
		Evidence: map[string]kbcli.Passage{"memo://chunk/1": {URI: "memo://chunk/1", Title: "Deadlines", Section: "Defaults", Text: "Calls time out after five seconds unless set."}},
	}
	for i := 1; i <= 30; i++ {
		f := kbcli.Fact{ID: fmt.Sprintf("f%02d", i), URI: fmt.Sprintf("memo://fact/f%02d", i), Namespace: "default", Statement: fmt.Sprintf("Agent fact %d.", i),
			Trust: "agent", RecordedAt: time.Now().Add(-time.Duration(i) * time.Hour)}
		if i%2 == 1 {
			f.Evidence = &kbcli.Passage{URI: fmt.Sprintf("memo://chunk/%d", 100+i), Title: "Notes", Text: fmt.Sprintf("Proof of fact %d.", i)}
		}
		kb.facts = append(kb.facts, f)
	}
	kb.facts = append(kb.facts, kbcli.Fact{ID: "u1", URI: "memo://fact/u1", Namespace: "default", Statement: "A fact the user said.", Trust: "user"})
	kb.summary[0].Facts["agent"] = 30
	return h, kb
}

// The Decisions page shows each item with both of its sides; each button
// records exactly the decision it says.
func TestTidyDecisions(t *testing.T) {
	h, kb := reviewHarness(t)
	body := h.enter(tidyPath("/tidy/decisions", "ns", "default"))
	lacks(t, "decisions page", body,
		"Two facts disagree about default deadline",
		"The default deadline is 5 seconds.", "The default deadline is 30 seconds.",
		`<button name="choice" value="keep:memo://fact/aaa">Keep this one</button>`,
		`<button name="choice" value="keep:memo://fact/bbb">Keep this one</button>`,
		"Deadlines</a> › Defaults", "Calls time out after five seconds unless set.",
		"Cites no passage: nothing in the knowledge base backs it.",
		"memors-mcp would suggest: memo://fact/bbb (trust user over agent)",
		"One thing or two?", "Postgres", "PostgreSQL", "91% alike", `value="accept" class="primary">The same thing: merge</button>`, `value="reject">Different things</button>`,
		"Stored twice?", "Restart the &lt;worker&gt; first.", "80% alike", `value="reviewed">Seen</button>`,
		`class="current" aria-current="page">Decisions</a>`)
	if strings.Contains(body, "<script") || strings.Contains(body, `value="p1"`) {
		t.Errorf("decisions page:\n%s", body)
	}

	decide := func(item, choice, reason string) string {
		t.Helper()
		code, body := h.post("/tidy/decide", tidyForm("ns", "default", "item", item, "choice", choice, "reason", reason))
		if code != 200 {
			t.Fatalf("decide %s %s: %d", item, choice, code)
		}
		return body
	}
	// What is kept must be one of the item's two facts, whatever the form says.
	for _, bad := range []string{"keep:memo://fact/zzz", "keep:memo://doc/aaa", "keep:", "accept", "reviewed", "promote"} {
		if body := decide("c1", bad, ""); !strings.Contains(body, `class="banner err"`) {
			t.Errorf("choice %q on a conflict was taken:\n%s", bad, body)
		}
	}
	if body := decide("m1", "keep:memo://fact/aaa", ""); !strings.Contains(body, "That choice does not fit the item.") {
		t.Errorf("keeping a fact on a merge:\n%s", body)
	}
	if body := decide("p1", "skip", ""); !strings.Contains(body, "no longer open") {
		t.Errorf("deciding an item that is no decision:\n%s", body)
	}
	if body := decide("gone", "skip", ""); !strings.Contains(body, "no longer open") {
		t.Errorf("deciding an unknown item:\n%s", body)
	}
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "submit") {
			t.Fatalf("a refused decision reached memors-mcp: %v", kb.seen())
		}
	}

	lacks(t, "after keeping", decide("c1", "keep:memo://fact/bbb", "  the docs say thirty  "), "Kept the fact you chose; the other is history now.")
	lacks(t, "after merging", decide("m1", "accept", ""), "Merged the two names.")
	body = decide("d1", "reviewed", "")
	lacks(t, "after the last one", body, "Marked as seen. Nothing was deleted.", "Nothing is waiting for your decision in <b>default</b>", `<button>Look for new work</button>`)
	want := []string{"submit c1 keep memo://fact/bbb because the docs say thirty", "submit m1 accept", "submit d1 reviewed"}
	var got []string
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "submit") {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("submitted %q, want %q", got, want)
	}
	if h.s.tidyBusy("work") {
		t.Error("the knowledge base is still claimed after deciding")
	}
}

func TestTidyDecisionChoices(t *testing.T) {
	h, kb := reviewHarness(t)
	h.enter(tidyPath("/tidy/decisions"))
	for _, c := range []struct{ item, choice, want, said string }{
		{"c1", "skip", "submit c1 skip", "Left as it is, and closed."},
		{"m1", "reject", "submit m1 reject", "Kept the two names apart."},
	} {
		_, body := h.post("/tidy/decide", tidyForm("ns", "default", "item", c.item, "choice", c.choice))
		if !strings.Contains(body, c.said) || !slices.Contains(kb.seen(), c.want) {
			t.Errorf("%s %s: calls %v\n%s", c.item, c.choice, kb.seen(), body)
		}
	}
}

// The Promote page pages through the facts an agent recorded; only ticked
// facts that the page showed are promoted, to user, and only while they
// are still at agent trust.
func TestTidyPromote(t *testing.T) {
	h, kb := reviewHarness(t)
	body := h.enter(tidyPath("/tidy/promote", "ns", "default"))
	lacks(t, "promote page", body, "30 facts to review · default · page 1",
		`<input type="checkbox" name="uri" value="memo://fact/f01" data-label="Agent fact 1.">`, `<input type="hidden" name="shown" value="memo://fact/f01">`,
		"Agent fact 25.", "Proof of fact 1.", "Cites no passage", `>Older ›</a>`,
		`<button name="do" value="ticked" class="primary">Promote the ticked facts</button>`, `<button name="do" value="all"`,
		`class="current" aria-current="page">Promote</a>`)
	if strings.Contains(body, "Agent fact 26.") || strings.Contains(body, "A fact the user said.") || strings.Contains(body, "‹ Newer") || strings.Contains(body, "<script") {
		t.Errorf("first page shows too much:\n%s", body)
	}
	_, second := h.get(h.s.Origin() + tidyPath("/tidy/promote", "ns", "default", "page", "2"))
	lacks(t, "second page", second, "Agent fact 26.", "Agent fact 30.", "‹ Newer", "page 2")
	if strings.Contains(second, "Older ›") || strings.Contains(second, "Agent fact 25.") {
		t.Errorf("second page:\n%s", second)
	}

	promote := func(form ...string) string {
		t.Helper()
		code, body := h.post("/tidy/promote", tidyForm(append([]string{"ns", "default", "page", "1"}, form...)...))
		if code != 200 {
			t.Fatalf("promote: %d", code)
		}
		return body
	}
	lacks(t, "nothing ticked", promote("shown", "memo://fact/f01", "do", "ticked"), "Tick the facts you vouch for first.")
	// Not a fact, not shown, or shown but not a fact: none of it is taken.
	lacks(t, "forged addresses", promote("shown", "memo://fact/f01", "shown", "memo://doc/x", "uri", "memo://fact/f02", "uri", "memo://doc/x", "uri", "memo://fact/f01 --to curated", "do", "ticked"),
		"Tick the facts you vouch for first.")
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "promote") {
			t.Fatalf("a refused promotion reached memors-mcp: %v", kb.seen())
		}
	}

	// Meanwhile someone promoted f03 further from a terminal: it is left alone.
	kb.mu.Lock()
	kb.facts[2].Trust = "curated"
	kb.mu.Unlock()
	body = promote("shown", "memo://fact/f01", "shown", "memo://fact/f02", "shown", "memo://fact/f03", "shown", "memo://fact/f04",
		"uri", "memo://fact/f01", "uri", "memo://fact/f03", "uri", "memo://fact/f01", "do", "ticked")
	lacks(t, "after promoting", body, "1 fact promoted: you vouch for it now.", "1 fact had been changed meanwhile and was left alone.")
	if !slices.Contains(kb.seen(), "promote memo://fact/f01,memo://fact/f03 to user if agent") {
		t.Errorf("calls = %v", kb.seen())
	}
	if strings.Contains(body, "Agent fact 1.") {
		t.Error("a promoted fact is still listed for review")
	}

	body = promote("shown", "memo://fact/f04", "shown", "memo://fact/f05", "uri", "memo://fact/f04", "do", "all")
	lacks(t, "after promoting all on the page", body, "2 facts promoted: you vouch for them now.")
	if !slices.Contains(kb.seen(), "promote memo://fact/f04,memo://fact/f05 to user if agent") {
		t.Errorf("calls = %v", kb.seen())
	}
	// A fact that is gone is reported, and the rest still go through.
	body = promote("shown", "memo://fact/nope", "shown", "memo://fact/f06", "do", "all")
	lacks(t, "one address failed", body, "1 fact promoted", "1 fact could not be promoted: not found")
	for _, c := range kb.seen() {
		if strings.Contains(c, "curated") || strings.Contains(c, " if  ") || (strings.HasPrefix(c, "promote") && !strings.HasSuffix(c, "to user if agent")) {
			t.Errorf("a promotion went beyond user, or without its guard: %q", c)
		}
	}
}

// While a run works on the knowledge base nothing is decided or promoted;
// nor when nothing may be changed.
func TestTidyReviewWaitsForARun(t *testing.T) {
	h, kb := reviewHarness(t)
	j := &fakeJobber{gate: make(chan struct{}), began: make(chan struct{}, 1)}
	h.s.d.Job = j.Job
	h.s.d.FindClaude = func(string) (string, error) { return "/opt/fake/claude", nil }
	h.enter(tidyPath("/tidy/compact"))
	f := h.follow("/tidy/compact", tidyForm("ns", "default"))
	f.until("Round 1")
	<-j.began

	_, body := h.get(h.s.Origin() + tidyPath("/tidy/decisions", "ns", "default"))
	lacks(t, "decisions during a run", body, "Decisions wait until it is done.", `<button name="choice" value="keep:memo://fact/aaa" disabled>`)
	_, body = h.get(h.s.Origin() + tidyPath("/tidy/promote", "ns", "default"))
	lacks(t, "promote during a run", body, "Promotions wait until it is done.", `<button name="do" value="ticked" class="primary" disabled>`)
	if _, body := h.post("/tidy/decide", tidyForm("ns", "default", "item", "m1", "choice", "accept")); !strings.Contains(body, "Something else is working on this knowledge base") {
		t.Errorf("a decision during a run:\n%s", body)
	}
	if _, body := h.post("/tidy/promote", tidyForm("ns", "default", "shown", "memo://fact/f01", "uri", "memo://fact/f01")); !strings.Contains(body, "Something else is working on this knowledge base") {
		t.Errorf("a promotion during a run:\n%s", body)
	}
	for _, c := range kb.seen() {
		if strings.HasPrefix(c, "submit") || strings.HasPrefix(c, "promote") {
			t.Fatalf("a change reached memors-mcp during a run: %v", kb.seen())
		}
	}
	h.post("/tidy/stop", tidyForm("ns", "default"))
	f.rest()
	waitRun(t, h)

	h.setServer(func(v *menu.ServerView) { v.Snapshot.Version = "0.1.0" })
	if _, body := h.post("/tidy/decide", tidyForm("ns", "default", "item", "m1", "choice", "accept")); !strings.Contains(body, "Restart the server from the menu bar") {
		t.Errorf("a decision against another version:\n%s", body)
	}
	if _, body := h.post("/tidy/promote", tidyForm("ns", "default", "shown", "memo://fact/f01", "uri", "memo://fact/f01")); !strings.Contains(body, "Restart the server from the menu bar") {
		t.Errorf("a promotion against another version:\n%s", body)
	}
}
