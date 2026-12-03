package compact

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kKEo/memors/internal/kb"
)

func questionPayload(t *testing.T, w *kb.WorkItem) QuestionPayload {
	t.Helper()
	var p QuestionPayload
	if err := json.Unmarshal(w.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// The whole loop: two agents ask the same thing → one open item, counted
// twice → it is routed to the registered expert → the expert adds the source
// and names it as the answer (dry run first) → asking again returns the
// answer → forgetting the answer lets the question open again.
func TestQuestionLifecycle(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	if _, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "  "}); err == nil {
		t.Fatal("an empty question was accepted")
	}
	if _, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: strings.Repeat("why ", 200)}); err == nil {
		t.Fatal("an overlong question was accepted")
	}
	if _, err := s.AddExpert(ctx, "billing", "", "billing-expert", "the billing repository", "cli", kb.ChannelCLI); err != nil {
		t.Fatal(err)
	}

	first, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "How are invoices numbered?", Context: "writing the export job",
		Tried: []string{"invoice number format"}, About: []string{"Invoice"}, Actor: "asker-a", Channel: kb.ChannelTool})
	if err != nil || !first.Created || first.Asks != 1 {
		t.Fatalf("first ask: %+v %v", first, err)
	}
	if len(first.Experts) != 1 || first.Experts[0].Actor != "billing-expert" {
		t.Errorf("experts told to the asker: %+v", first.Experts)
	}
	second, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "how are INVOICES   numbered", Tried: []string{"invoice numbering", "invoice number format"}, Actor: "asker-b", Channel: kb.ChannelTool})
	if err != nil || second.Created || second.Item.ID != first.Item.ID || second.Asks != 2 {
		t.Fatalf("second ask: created=%v asks=%d err=%v", second.Created, second.Asks, err)
	}
	p := questionPayload(t, second.Item)
	if p.Question != "How are invoices numbered?" || p.Context != "writing the export job" || len(p.AskedBy) != 2 || len(p.Tried) != 2 {
		t.Errorf("merged payload: %+v", p)
	}
	if !strings.HasPrefix(p.Reason, "asked 2 time(s): ") {
		t.Errorf("reason = %q", p.Reason)
	}
	// The same words in another namespace are another question.
	if other, err := Inquire(ctx, s, InquireInput{Namespace: "shipping", Question: "How are invoices numbered?", Actor: "asker-a", Channel: kb.ChannelTool}); err != nil || !other.Created {
		t.Fatalf("other namespace: %+v %v", other, err)
	}
	// Generate does not touch questions, and lists them with everything else.
	if _, err := Generate(ctx, s, "billing", nil); err != nil {
		t.Fatal(err)
	}

	items, mine, err := Questions(ctx, s, "", "open", "billing-expert")
	if err != nil || len(items) != 2 || mine != 1 {
		t.Fatalf("questions for the expert: %d items, %d for it (%v)", len(items), mine, err)
	}
	if _, mine, _ := Questions(ctx, s, "", "open", "asker-a"); mine != 0 {
		t.Errorf("questions for a non-expert: %d", mine)
	}
	if routed := questionPayload(t, itemOf(t, items, KindQuestion, "export job")); !routed.ForYou || len(routed.Experts) != 1 {
		t.Errorf("routed payload: %+v", routed)
	}

	id := first.Item.ID
	if _, err := Submit(ctx, s, id, Result{}, false, "billing-expert", kb.ChannelTool); err == nil {
		t.Fatal("a question was closed without an answer")
	}
	if _, err := Submit(ctx, s, id, Result{Answer: []string{"memo://doc/nope"}}, false, "billing-expert", kb.ChannelTool); err == nil {
		t.Fatal("an answer that does not exist was accepted")
	}
	doc := ingest(t, s, "billing", "https://example.test/invoices", "Invoice numbering", "Invoices are numbered per legal entity and year, as INV-<entity>-<year>-<sequence>.")
	fact, err := s.Remember(ctx, kb.RememberInput{Namespace: "billing", Statement: "Invoice numbers restart every year", Trust: kb.TrustAgent, Origin: kb.OriginAgentDerived, Actor: "billing-expert", Channel: kb.ChannelTool})
	if err != nil {
		t.Fatal(err)
	}
	answer := []string{doc.URI, fact.URI}
	dry, err := Submit(ctx, s, id, Result{Answer: answer}, true, "billing-expert", kb.ChannelTool)
	if err != nil || dry.Applied || len(dry.Answers) != 2 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	if len(dry.Warnings) != 1 || !strings.Contains(dry.Warnings[0], "no evidence") {
		t.Errorf("dry run warnings: %v", dry.Warnings)
	}
	// Anyone may answer; a client that is not registered gets a warning.
	rep, err := Submit(ctx, s, id, Result{Answer: answer, Reason: "from the billing repository"}, false, "passer-by", kb.ChannelTool)
	if err != nil || !rep.Applied {
		t.Fatalf("submit: %+v %v", rep, err)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "not a registered expert") {
		t.Errorf("warnings: %v", rep.Warnings)
	}
	if _, err := Submit(ctx, s, id, Result{Answer: answer}, false, "billing-expert", kb.ChannelTool); err == nil {
		t.Fatal("a closed question was answered again")
	}

	again, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "How are invoices numbered?", Actor: "asker-c", Channel: kb.ChannelTool})
	if err != nil || again.Item != nil || len(again.Answered) != 2 || again.AnsweredItem != id {
		t.Fatalf("ask after the answer: %+v %v", again, err)
	}
	reopened, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "How are invoices numbered?", Reopen: true, Actor: "asker-c", Channel: kb.ChannelTool})
	if err != nil || !reopened.Created || reopened.Asks != 1 {
		t.Fatalf("reopen: %+v %v", reopened, err)
	}
	// Dismissing is the ordinary skip.
	if rep, err := Submit(ctx, s, reopened.Item.ID, Result{Skip: true, Reason: "already answered"}, false, "billing-expert", kb.ChannelTool); err != nil || !rep.Applied {
		t.Fatalf("skip: %+v %v", rep, err)
	}
}

// An answer that was in the knowledge base before the question was asked is
// accepted, with a warning that search missed it.
func TestQuestionAnsweredByAnOlderRecord(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	doc := ingest(t, s, "billing", "https://example.test/vat", "VAT rounding", "VAT is rounded per invoice line, half up.")
	clock := s.Now().Add(3600e9)
	s.SetNow(func() time.Time { return clock })
	q, err := Inquire(ctx, s, InquireInput{Namespace: "billing", Question: "Is tax rounded per line or per invoice?", Tried: []string{"tax rounding"}, Actor: "asker", Channel: kb.ChannelTool})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Submit(ctx, s, q.Item.ID, Result{Answer: []string{doc.URI}}, false, "cli", kb.ChannelCLI)
	if err != nil || !rep.Applied {
		t.Fatalf("submit: %+v %v", rep, err)
	}
	if len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], `search missed it for "tax rounding"`) {
		t.Errorf("warnings: %v", rep.Warnings)
	}
}
