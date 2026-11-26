package asklog

import (
	"os"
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
