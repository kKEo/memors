package kb

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestExpertsRegisterRouteAndRemove(t *testing.T) {
	s, _ := openTestStore(t, nil)
	ctx := context.Background()
	if _, err := s.AddExpert(ctx, "", "", "docs-agent", "", "cli", ChannelCLI); err == nil {
		t.Fatal("an expert without a namespace was accepted")
	}
	if _, err := s.AddExpert(ctx, "platform", "", "docs-agent", "the wiki", "cli", ChannelCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddExpert(ctx, "platform", "grpc/grpc-go", "grpc-agent", "the repo", "cli", ChannelCLI); err != nil {
		t.Fatal(err)
	}
	// The same registration again updates the sources text, no second row.
	e, err := s.AddExpert(ctx, "platform", "", "docs-agent", "the wiki and the handbook", "cli", ChannelCLI)
	if err != nil || e.Sources != "the wiki and the handbook" {
		t.Fatalf("re-register: %+v %v", e, err)
	}
	all, err := s.ListExperts(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("list = %+v (%v), want 2", all, err)
	}
	names := func(es []Expert) []string {
		var out []string
		for _, e := range es {
			out = append(out, e.Actor)
		}
		return out
	}
	// A question about a library goes to its expert first, then to the
	// namespace's; a question about another library only to the namespace's.
	if got, _ := s.ExpertsFor(ctx, "platform", "grpc/grpc-go"); len(got) != 2 || got[0].Actor != "grpc-agent" {
		t.Errorf("for grpc: %v", names(got))
	}
	if got, _ := s.ExpertsFor(ctx, "platform", "other/lib"); len(got) != 1 || got[0].Actor != "docs-agent" {
		t.Errorf("for another library: %v", names(got))
	}
	if got, _ := s.ExpertsFor(ctx, "platform", ""); len(got) != 2 {
		t.Errorf("for no library: %v", names(got))
	}
	if got, _ := s.ExpertsFor(ctx, "elsewhere", ""); len(got) != 0 {
		t.Errorf("for another namespace: %v", names(got))
	}
	if err := s.RemoveExpert(ctx, "platform", "", "docs-agent", "cli", ChannelCLI); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveExpert(ctx, "platform", "", "docs-agent", "cli", ChannelCLI); !errors.Is(err, ErrNotFound) {
		t.Errorf("second remove: %v, want not found", err)
	}
}

func TestMergeWorkItemKeepsOneOpenItem(t *testing.T) {
	s, _ := openTestStore(t, nil)
	ctx := context.Background()
	type payload struct {
		Asks int `json:"asks"`
	}
	bump := func(old []byte) (any, error) {
		var p payload
		if old != nil {
			if err := json.Unmarshal(old, &p); err != nil {
				return nil, err
			}
		}
		p.Asks++
		return p, nil
	}
	first, created, err := s.MergeWorkItem(ctx, "platform", WorkKindQuestion, "platform|how are invoices numbered", bump)
	if err != nil || !created {
		t.Fatalf("first: created=%v err=%v", created, err)
	}
	second, created, err := s.MergeWorkItem(ctx, "platform", WorkKindQuestion, "platform|how are invoices numbered", bump)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("second: created=%v id=%s want %s err=%v", created, second.ID, first.ID, err)
	}
	var p payload
	if err := json.Unmarshal(second.Payload, &p); err != nil || p.Asks != 2 {
		t.Fatalf("payload = %s (%v), want asks 2", second.Payload, err)
	}
	st, err := s.Status(ctx)
	if err != nil || st.Pages.OpenQuestions != 1 || st.Pages.OpenWorkItems != 0 {
		t.Fatalf("status: questions=%d work=%d err=%v", st.Pages.OpenQuestions, st.Pages.OpenWorkItems, err)
	}
	if _, err := s.LastClosedWorkItem(ctx, WorkKindQuestion, first.Subject, "done"); !errors.Is(err, ErrNotFound) {
		t.Errorf("last closed before closing: %v", err)
	}
	if err := s.CloseWorkItem(ctx, first.ID, "done", map[string]any{"answer": []string{"memo://doc/x"}}, "expert"); err != nil {
		t.Fatal(err)
	}
	if w, err := s.LastClosedWorkItem(ctx, WorkKindQuestion, first.Subject, "done"); err != nil || w.ID != first.ID {
		t.Errorf("last closed: %+v %v", w, err)
	}
	// Once closed, the same subject opens a new item.
	if third, created, err := s.MergeWorkItem(ctx, "platform", WorkKindQuestion, first.Subject, bump); err != nil || !created || third.ID == first.ID {
		t.Errorf("after close: created=%v err=%v", created, err)
	}
}
