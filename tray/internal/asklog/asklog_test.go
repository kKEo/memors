package asklog

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLog(t *testing.T) {
	home := t.TempDir()
	l := Open(home)
	if got, err := l.Entries(); err != nil || len(got) != 0 {
		t.Fatalf("an empty record = %v, %v", got, err)
	}
	cost := 0.0125
	at := time.Date(2026, 11, 26, 18, 5, 0, 0, time.UTC)
	first := Entry{Time: at, Server: "http://127.0.0.1:8765", KB: "work", Question: "why?", Answer: "Because.\nSee memo://doc/1.", Outcome: Answered,
		Steps: []Step{{Tool: "search", Detail: "why"}}, Turns: 3, DurationMS: 4200, CostUSD: &cost, InputTokens: 10, OutputTokens: 20, Models: []string{"claude-a"}}
	if err := l.Append(first); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(Entry{Time: at.Add(time.Minute), KB: "work", Question: "and then?", Outcome: Stopped}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(Path(home))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v, %v", fi, err)
	}
	// A line someone broke by hand does not hide the rest.
	f, _ := os.OpenFile(Path(home), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("not json\n{\"id\":\"no question\"}\n")
	f.Close()
	got, err := l.Entries()
	if err != nil || len(got) != 2 {
		t.Fatalf("entries = %+v, %v", got, err)
	}
	e := got[0]
	if !strings.HasPrefix(e.ID, "20261126T180500-") || e.Question != "why?" || e.Answer != first.Answer || e.CostUSD == nil || *e.CostUSD != cost ||
		e.Steps[0] != first.Steps[0] || !e.Time.Equal(at) || e.Models[0] != "claude-a" {
		t.Errorf("first entry = %+v", e)
	}
	if got[1].CostUSD != nil || got[1].Outcome != Stopped || got[1].ID == e.ID {
		t.Errorf("second entry = %+v", got[1])
	}
	if err := l.Clear(); err != nil {
		t.Fatal(err)
	}
	if got, _ := l.Entries(); len(got) != 0 {
		t.Errorf("after Clear: %d entries", len(got))
	}
	if err := l.Clear(); err != nil {
		t.Errorf("clearing an empty record: %v", err)
	}
}

// A record that outgrows its bound loses its older half, never the newest.
func TestLogTrims(t *testing.T) {
	l := Open(t.TempDir())
	l.max = 4 << 10
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 100 {
		if err := l.Append(Entry{Time: at.Add(time.Duration(i) * time.Minute), Question: strings.Repeat("q", 200), Turns: i + 1, Outcome: Answered}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := l.Entries()
	if n := len(got); n == 0 || n >= 100 || got[n-1].Turns != 100 || got[0].Turns == 1 {
		t.Fatalf("%d entries left, the last with turns %d", n, got[len(got)-1].Turns)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Turns != got[i-1].Turns+1 {
			t.Fatalf("entries out of order at %d", i)
		}
	}
	if fi, _ := os.Stat(l.Path()); fi.Size() > 2*l.max {
		t.Errorf("the file is %d bytes", fi.Size())
	}
}

func TestConversations(t *testing.T) {
	at := time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC)
	min := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	a, b := "http://a", "http://b"
	entries := []Entry{
		// Older records, without conversations: grouped by guess, per server.
		{ID: "l1", Time: min(0), Server: a, KB: "work", Question: "first?"},
		{ID: "l2", Time: min(1), Server: b, KB: "home", Question: "elsewhere?"},
		{ID: "l3", Time: min(2), Server: a, KB: "work", Question: "and then?", Context: 1},
		{ID: "l4", Time: min(3), Server: a, KB: "work", Question: "Summarize", Kind: KindSummary, Context: 2},
		{ID: "l5", Time: min(4), Server: a, KB: "work", Question: "fresh start?"},
		// Kept conversations; e2 was asked again as e3.
		{ID: "e1", Time: min(5), Server: a, KB: "work", Conversation: "c1", Question: "one?"},
		{ID: "e2", Time: min(6), Server: a, KB: "work", Conversation: "c2", Question: "two?"},
		{ID: "e3", Time: min(7), Server: a, KB: "work", Conversation: "c2", Question: "two?", Replaces: "e2"},
		{ID: "e4", Time: min(8), Server: a, KB: "work", Conversation: "c1", Question: "one more?", Context: 1},
		// A resumed older conversation carries on under its made-up ID.
		{ID: "e5", Time: min(9), Server: a, KB: "work", Conversation: "legacy-l1", Question: "back to first?", Context: 3},
	}
	var got []string
	for _, c := range Conversations(entries) {
		ids := c.ID + ":"
		for _, e := range c.Entries {
			ids += " " + e.ID
		}
		got = append(got, ids)
	}
	want := []string{"legacy-l1: l1 l3 l4 e5", "c1: e1 e4", "c2: e3", "legacy-l5: l5", "legacy-l2: l2"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("conversations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Rounds of a Tidy run are in the record for their cost, and are no
// conversation.
func TestTidyRoundsAreNoConversation(t *testing.T) {
	entries := []Entry{
		{ID: "a", Conversation: "c1", Server: "s", KB: "work", Question: "why?"},
		{ID: "b", Conversation: "run1", Server: "s", KB: "work", Kind: KindCompact, Question: "Compact default (round 1)"},
		{ID: "c", Conversation: "run2", Server: "s", KB: "work", Kind: KindLearn, Question: "Learn default (round 1)"},
	}
	convs := Conversations(entries)
	if len(convs) != 1 || convs[0].ID != "c1" || len(convs[0].Entries) != 1 {
		t.Fatalf("conversations = %+v", convs)
	}
	if !entries[1].Tidy() || !entries[2].Tidy() || entries[0].Tidy() {
		t.Error("Tidy() misjudges an entry")
	}
}

// An Ask Me Anything question keeps its sources, where each address came
// from and where each lookup went.
func TestLogKeepsAMA(t *testing.T) {
	l := Open(t.TempDir())
	e := Entry{Time: time.Now(), AMA: true, Question: "q", Outcome: Answered, Sources: []string{"work", "web"},
		Origins: map[string]string{"memo://doc/1": "http://127.0.0.1:8765"},
		Steps:   []Step{{Tool: "search", Detail: "ttl", Source: "work"}, {Tool: "WebSearch", Detail: "ttl", Source: "web"}}}
	if err := l.Append(e); err != nil {
		t.Fatal(err)
	}
	got, err := l.Entries()
	if err != nil || len(got) != 1 {
		t.Fatalf("entries = %+v, %v", got, err)
	}
	g := got[0]
	if !g.AMA || !slices.Equal(g.Sources, e.Sources) || g.Origins["memo://doc/1"] != "http://127.0.0.1:8765" || !slices.Equal(g.Steps, e.Steps) {
		t.Errorf("entry = %+v", g)
	}
}
