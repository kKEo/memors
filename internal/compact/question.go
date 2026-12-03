package compact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/kKEo/memors/internal/kb"
)

// KindQuestion is a question somebody asked because the knowledge base had no
// answer. Unlike the other kinds it is not found by a scan: a caller opens it
// (Inquire), and whoever can reach the sources closes it by naming the records
// that now hold the answer. Experts are the clients a human registered for the
// namespace; they are told about the question, nobody else is kept from
// answering it.
const KindQuestion = kb.WorkKindQuestion

// Limits on a question, so the queue stays readable.
const (
	MaxQuestionLen = 500
	maxAskers      = 20
	maxTried       = 10
)

// QuestionScope narrows a question to a library, a version or tags, as a
// search scope does.
type QuestionScope struct {
	Library string   `json:"library,omitempty"`
	Version string   `json:"version,omitempty"`
	Tags    []string `json:"tags,omitempty"`
}

// Asker is one client that asked, and when it last did.
type Asker struct {
	Actor string    `json:"actor"`
	At    time.Time `json:"at"`
}

// QuestionPayload is what the answering agent gets for a question item.
type QuestionPayload struct {
	Question string         `json:"question"`
	Context  string         `json:"context,omitempty"` // what the asker needed it for
	Scope    *QuestionScope `json:"scope,omitempty"`
	About    []string       `json:"about,omitempty"` // names the question is about
	Tried    []string       `json:"tried,omitempty"` // searches that found nothing
	AskedBy  []Asker        `json:"asked_by"`
	Asks     int            `json:"asks"`
	Reason   string         `json:"reason"`
	Guide    string         `json:"guide,omitempty"`
	// Filled when the item is listed, never stored: who is registered for
	// it, and whether the caller is one of them.
	Experts []kb.Expert `json:"experts,omitempty"`
	ForYou  bool        `json:"for_you,omitempty"`
}

const questionGuide = "add what answers this from a source you can reach (ingest the document, remember facts with evidence_uri), then submit(item_id, answer: [the memo:// addresses]); submit(item_id, skip: true, reason) when it cannot be answered"

// InquireInput is one request to record a question.
type InquireInput struct {
	Namespace string
	Question  string
	Context   string
	Scope     *QuestionScope
	About     []string
	Tried     []string
	// Reopen opens the question even though it was answered before.
	Reopen  bool
	Actor   string
	Channel string
}

// InquireResult says what recording the question did.
type InquireResult struct {
	Item    *kb.WorkItem
	Created bool
	Asks    int
	// Answered holds the addresses recorded as the answer when this question
	// was closed before; no item is opened then.
	Answered     []string
	AnsweredItem string
	Experts      []kb.Expert
}

// questionAnswer is what a closed question keeps as its result.
type questionAnswer struct {
	Answer     []string `json:"answer"`
	Reason     string   `json:"reason,omitempty"`
	AnsweredBy string   `json:"answered_by,omitempty"`
}

// Inquire records that something is missing from the knowledge base. Asking
// the same thing again (same namespace, same words after normalising) adds
// the asker to the open item and counts the ask; a question answered before
// returns that answer instead, unless Reopen is set or the answer is gone.
func Inquire(ctx context.Context, store *kb.Store, in InquireInput) (*InquireResult, error) {
	q := strings.Join(strings.Fields(in.Question), " ")
	if q == "" {
		return nil, errors.New("question is required: say what you looked for and did not find")
	}
	if len(q) > MaxQuestionLen {
		return nil, fmt.Errorf("the question is %d characters; keep it under %d and put the background in context", len(q), MaxQuestionLen)
	}
	norm := normaliseQuestion(q)
	if norm == "" {
		return nil, errors.New("the question has no words in it")
	}
	ns := in.Namespace
	if ns == "" {
		ns = "default"
	}
	subject := ns + "|" + norm
	out := &InquireResult{}
	library := ""
	if in.Scope != nil {
		library = in.Scope.Library
	}
	experts, err := store.ExpertsFor(ctx, ns, library)
	if err != nil {
		return nil, err
	}
	out.Experts = experts

	if !in.Reopen {
		prev, err := store.LastClosedWorkItem(ctx, KindQuestion, subject, "done")
		switch {
		case err == nil:
			var a questionAnswer
			_ = json.Unmarshal(prev.Result, &a)
			if live := liveAnswers(ctx, store, a.Answer); len(live) > 0 {
				out.Answered, out.AnsweredItem = live, prev.ID
				return out, nil
			}
		case !errors.Is(err, kb.ErrNotFound):
			return nil, err
		}
	}

	now := store.Now().UTC()
	w, created, err := store.MergeWorkItem(ctx, ns, KindQuestion, subject, func(old []byte) (any, error) {
		p := QuestionPayload{Question: q, Context: strings.TrimSpace(in.Context), Scope: cleanScope(in.Scope)}
		if old != nil {
			if err := json.Unmarshal(old, &p); err != nil {
				return nil, err
			}
			if p.Context == "" {
				p.Context = strings.TrimSpace(in.Context)
			}
			if p.Scope == nil {
				p.Scope = cleanScope(in.Scope)
			}
		}
		p.About = union(p.About, in.About, 0)
		p.Tried = union(p.Tried, in.Tried, maxTried)
		p.AskedBy = addAsker(p.AskedBy, in.Actor, now)
		p.Asks++
		p.Reason = fmt.Sprintf("asked %d time(s): %s", p.Asks, p.Question)
		p.Guide = questionGuide
		p.Experts, p.ForYou = nil, false
		out.Asks = p.Asks
		return p, nil
	})
	if err != nil {
		return nil, err
	}
	out.Item, out.Created = w, created
	if err := store.Audit(ctx, in.Actor, in.Channel, "inquire", "question/"+w.ID, map[string]any{"question": q, "namespace": ns, "asks": out.Asks, "new": created}); err != nil {
		return nil, err
	}
	return out, nil
}

// normaliseQuestion makes two wordings of one question compare equal where
// only case, spacing or punctuation differ. It does not try to judge meaning.
func normaliseQuestion(q string) string {
	var sb strings.Builder
	space := false
	for _, r := range strings.ToLower(q) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '/' || r == '-':
			if space && sb.Len() > 0 {
				sb.WriteByte(' ')
			}
			space = false
			sb.WriteRune(r)
		default:
			space = true
		}
	}
	return strings.Trim(sb.String(), ".-/ ")
}

func cleanScope(s *QuestionScope) *QuestionScope {
	if s == nil || (s.Library == "" && s.Version == "" && len(s.Tags) == 0) {
		return nil
	}
	c := *s
	return &c
}

// union appends the new values not already present (compared without case),
// keeping at most max of them when max > 0.
func union(have, add []string, max int) []string {
	seen := map[string]bool{}
	for _, v := range have {
		seen[strings.ToLower(v)] = true
	}
	for _, v := range add {
		v = strings.TrimSpace(v)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		if max > 0 && len(have) >= max {
			break
		}
		seen[strings.ToLower(v)] = true
		have = append(have, v)
	}
	return have
}

func addAsker(list []Asker, actor string, at time.Time) []Asker {
	if actor == "" {
		actor = "unknown"
	}
	for i := range list {
		if list[i].Actor == actor {
			list[i].At = at
			return list
		}
	}
	if len(list) >= maxAskers {
		return list
	}
	return append(list, Asker{Actor: actor, At: at})
}

// liveAnswers returns the addresses that still resolve.
func liveAnswers(ctx context.Context, store *kb.Store, uris []string) []string {
	var out []string
	for _, u := range uris {
		if _, err := answerRecordedAt(ctx, store, u); err == nil {
			out = append(out, u)
		}
	}
	return out
}

// answerRecordedAt checks that an answer address resolves to a live record
// and returns when that record was written (zero when the kind keeps no
// such time).
func answerRecordedAt(ctx context.Context, store *kb.Store, uri string) (time.Time, error) {
	kind, id, err := kb.ParseURI(uri)
	if err != nil {
		return time.Time{}, err
	}
	switch kind {
	case "fact":
		f, err := store.ReadFact(ctx, id)
		if err != nil {
			return time.Time{}, err
		}
		if f.InvalidatedAt != nil {
			return time.Time{}, fmt.Errorf("%s is no longer current (superseded or invalidated)", uri)
		}
		return f.RecordedAt, nil
	case "doc":
		d, err := store.ReadDocument(ctx, id)
		if err != nil {
			return time.Time{}, err
		}
		return d.CreatedAt, nil
	case "chunk", "source", "page":
		if _, _, err := store.Read(ctx, uri); err != nil {
			return time.Time{}, err
		}
		return time.Time{}, nil
	default:
		return time.Time{}, fmt.Errorf("%s cannot be an answer: name a memo://doc, chunk, source, page or fact address", uri)
	}
}

// RouteQuestion fills in, for a question item, the experts registered for it
// and whether caller is one of them. It changes the item's payload in memory
// only. Items of other kinds are left alone.
func RouteQuestion(ctx context.Context, store *kb.Store, w *kb.WorkItem, caller string) (forCaller bool, err error) {
	if w.Kind != KindQuestion {
		return false, nil
	}
	var p QuestionPayload
	if err := json.Unmarshal(w.Payload, &p); err != nil {
		return false, err
	}
	library := ""
	if p.Scope != nil {
		library = p.Scope.Library
	}
	experts, err := store.ExpertsFor(ctx, w.Namespace, library)
	if err != nil {
		return false, err
	}
	p.Experts, p.ForYou = experts, isExpert(experts, caller)
	b, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	w.Payload = b
	return p.ForYou, nil
}

func isExpert(experts []kb.Expert, actor string) bool {
	for _, e := range experts {
		if e.Actor == actor {
			return true
		}
	}
	return false
}

// Questions lists question items (state "open", "done", "skipped" or "" for
// all) in a namespace or, with an empty ns, in all of them, each routed for
// caller. forCaller counts the open ones caller is registered for.
func Questions(ctx context.Context, store *kb.Store, ns, state, caller string) (items []kb.WorkItem, forCaller int, err error) {
	items, err = store.ListWorkItems(ctx, ns, KindQuestion, state, 0)
	if err != nil {
		return nil, 0, err
	}
	for i := range items {
		mine, err := RouteQuestion(ctx, store, &items[i], caller)
		if err != nil {
			return nil, 0, err
		}
		if mine && items[i].State == "open" {
			forCaller++
		}
	}
	return items, forCaller, nil
}

// submitQuestion closes a question by recording which addresses answer it.
// The knowledge itself was added before, through ingest or remember: this
// only links the question to it.
func submitQuestion(ctx context.Context, store *kb.Store, w *kb.WorkItem, res Result, rep *Report, dryRun bool, actor, channel string) error {
	var p QuestionPayload
	if err := json.Unmarshal(w.Payload, &p); err != nil {
		return err
	}
	var answers []string
	for _, a := range res.Answer {
		if a = strings.TrimSpace(a); a != "" && !containsString(answers, a) {
			answers = append(answers, a)
		}
	}
	if len(answers) == 0 {
		return errors.New("a question item needs answer: the memo:// addresses that now hold the answer (ingest or remember it first), or skip: true with a reason")
	}
	older, noEvidence := 0, 0
	for _, a := range answers {
		at, err := answerRecordedAt(ctx, store, a)
		if err != nil {
			return fmt.Errorf("answer %s: %w", a, err)
		}
		if !at.IsZero() && at.Before(w.CreatedAt) {
			older++
		}
		if kind, id, _ := kb.ParseURI(a); kind == "fact" {
			if f, err := store.ReadFact(ctx, id); err == nil && f.EvidenceChunkID == nil {
				noEvidence++
			}
		}
	}
	if older == len(answers) {
		msg := "every answer was already in the knowledge base when the question was asked: search missed it"
		if len(p.Tried) > 0 {
			msg += " for " + strings.Join(quoteAll(p.Tried), ", ")
		}
		rep.Warnings = append(rep.Warnings, msg)
	}
	if noEvidence > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%d fact(s) in the answer cite no evidence passage", noEvidence))
	}
	library := ""
	if p.Scope != nil {
		library = p.Scope.Library
	}
	experts, err := store.ExpertsFor(ctx, w.Namespace, library)
	if err != nil {
		return err
	}
	if len(experts) > 0 && channel == kb.ChannelTool && !isExpert(experts, actor) {
		var names []string
		for _, e := range experts {
			names = append(names, e.Actor)
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s is not a registered expert for this question (registered: %s)", actor, strings.Join(names, ", ")))
	}
	rep.Answers = answers
	rep.Diff = "? " + p.Question + "\n"
	for _, a := range answers {
		rep.Diff += "+ " + a + "\n"
	}
	if dryRun {
		rep.Note = "dry run: the question stays open"
		return nil
	}
	if err := store.CloseWorkItem(ctx, w.ID, "done", questionAnswer{Answer: answers, Reason: res.Reason, AnsweredBy: actor}, actor); err != nil {
		return err
	}
	rep.Applied = true
	return store.Audit(ctx, actor, channel, "answer", "question/"+w.ID, map[string]any{"question": p.Question, "answer": answers, "reason": res.Reason})
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func quoteAll(list []string) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = fmt.Sprintf("%q", v)
	}
	return out
}
