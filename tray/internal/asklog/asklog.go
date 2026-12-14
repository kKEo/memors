// Package asklog keeps a record of every question asked through Ask the
// Knowledge Base: what was asked, of which knowledge base, what came of it
// and what it cost. The record is one JSON object per line in
// <MEMORS_HOME>/ask-log.jsonl, readable by the owner only, appended to as
// questions finish. Nothing reads it but the Ask history page, so it can
// be opened, edited or deleted by hand.
package asklog

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The outcomes of a question.
const (
	Answered = "answered"
	Failed   = "failed"  // claude gave no answer; Error says why
	Stopped  = "stopped" // stopped from the window; Answer is what there was
)

// KindSummary marks an entry that is a write-up of a conversation, not a
// question to the knowledge base.
const KindSummary = "summary"

// KindCarried marks an entry that is no question either: the write-up a
// conversation was begun from (From), carried over as its context. Claude
// did not run for it.
const KindCarried = "carried"

// KindCompact and KindLearn mark an entry that is one round of a Tidy run:
// Claude Code writing pages (compact), or notes and facts from documents
// (learn). Its Conversation is the run, and Question says what the round
// was. They are in the record for what they cost; they are no conversation.
const (
	KindCompact = "compact"
	KindLearn   = "learn"
)

// Tidy reports whether the entry is a round of a Tidy run.
func (e Entry) Tidy() bool { return e.Kind == KindCompact || e.Kind == KindLearn }

// Entry is one question and what came of it.
type Entry struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"` // when it was asked
	// Server is the server's key in the menu (its URL) and KB the
	// knowledge base it serves.
	Server string `json:"server"`
	KB     string `json:"kb"`
	// Conversation is the Ask window conversation the question belongs
	// to; empty in records written before conversations were kept.
	Conversation string `json:"conversation,omitempty"`
	// Replaces is the entry this one was asked again in place of (Ask
	// again, Try again, Summarize again).
	Replaces string `json:"replaces,omitempty"`
	// Context is how many earlier exchanges the question was asked with.
	Context int `json:"context,omitempty"`
	// Kind is KindSummary for a write-up of the conversation, whose Style
	// is how it was written (compact or article), Context the answers it
	// covers and Question what the window showed for it.
	Kind  string `json:"kind,omitempty"`
	Style string `json:"style,omitempty"`
	// Details is what the reader asked of a write-up, and Revised says it
	// revised the write-up it replaces rather than being written anew.
	Details string `json:"details,omitempty"`
	Revised bool   `json:"revised,omitempty"`
	// From is the write-up a KindCarried entry carries over.
	From string `json:"from,omitempty"`
	// AMA marks an entry from the Ask Me Anything window, which has no
	// Server or KB: Sources names the knowledge bases it went to, and
	// "web"; none means the model answered alone. Origins gives, for each
	// memo:// address the knowledge bases returned, the server key of the
	// one it came from.
	AMA      bool              `json:"ama,omitempty"`
	Sources  []string          `json:"sources,omitempty"`
	Origins  map[string]string `json:"origins,omitempty"`
	Question string            `json:"question"`
	Answer   string            `json:"answer,omitempty"` // markdown, as claude wrote it
	Outcome  string            `json:"outcome"`
	Error    string            `json:"error,omitempty"`
	Steps    []Step            `json:"steps,omitempty"`
	// Titles names the memo:// addresses the knowledge base returned.
	Titles map[string]string `json:"titles,omitempty"`

	Turns      int   `json:"turns,omitempty"`
	DurationMS int64 `json:"duration_ms,omitempty"`
	// CostUSD is what claude reported the question cost; nil when it
	// reported nothing (a question that was stopped or ran out of time).
	CostUSD          *float64 `json:"cost_usd,omitempty"`
	InputTokens      int      `json:"input_tokens,omitempty"`
	OutputTokens     int      `json:"output_tokens,omitempty"`
	CacheReadTokens  int      `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int      `json:"cache_write_tokens,omitempty"`
	ThinkingTokens   int      `json:"thinking_tokens,omitempty"`
	Models           []string `json:"models,omitempty"` // the models that worked on it
	// PerModel is the tokens and cost of each model that worked on it.
	PerModel []ModelUse `json:"per_model,omitempty"`
	// APIDurationMS is the time claude spent waiting for the model.
	APIDurationMS int64 `json:"api_duration_ms,omitempty"`
	// SessionID is claude's session, and StopReason how claude said the
	// run ended (success, error_max_turns, error_max_budget_usd, ...).
	SessionID  string `json:"session_id,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
	// How Claude Code was run: tray.json's ask settings, with the
	// defaults filled in. Instructions says instructions were added to
	// the system prompt.
	Auth           string  `json:"auth,omitempty"`
	Model          string  `json:"model,omitempty"`
	Effort         string  `json:"effort,omitempty"`
	MaxTurns       int     `json:"max_turns,omitempty"`
	TimeoutSeconds int     `json:"timeout_seconds,omitempty"`
	MaxBudgetUSD   float64 `json:"max_budget_usd,omitempty"`
	Instructions   bool    `json:"instructions,omitempty"`
}

// ModelUse is what one model took of a question.
type ModelUse struct {
	Model            string   `json:"model"`
	InputTokens      int      `json:"input_tokens,omitempty"`
	OutputTokens     int      `json:"output_tokens,omitempty"`
	CacheReadTokens  int      `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int      `json:"cache_write_tokens,omitempty"`
	CostUSD          *float64 `json:"cost_usd,omitempty"`
}

// Step is one call to a knowledge-base tool.
type Step struct {
	Tool   string `json:"tool"`
	Detail string `json:"detail,omitempty"`
	// Source names the knowledge base the tool went to, or "web", for a
	// question asked in the Ask Me Anything window.
	Source string `json:"source,omitempty"`
}

// MaxBytes is the size the file is kept under: once an entry takes it
// past this, the older half of the entries is dropped.
const MaxBytes = 16 << 20

// Log is the record on disk.
type Log struct {
	path string
	max  int64
	mu   sync.Mutex
}

// Path is where the record of the tray under homeDir is kept.
func Path(homeDir string) string { return filepath.Join(homeDir, "ask-log.jsonl") }

// Open returns the record under homeDir; the file is created by the first
// Append.
func Open(homeDir string) *Log { return &Log{path: Path(homeDir), max: MaxBytes} }

// Path is the file.
func (l *Log) Path() string { return l.path }

// NewID makes an ID for an entry, or a conversation, begun at t.
func NewID(t time.Time) string {
	return t.UTC().Format("20060102T150405") + "-" + rand.Text()[:6]
}

// Append adds e, giving it an ID when it has none.
func (l *Log) Append(e Entry) error {
	if e.ID == "" {
		e.ID = NewID(e.Time)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	size := int64(0)
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	if size > l.max {
		return l.trim()
	}
	return nil
}

// trim drops the older half of the entries. Call with l.mu held.
func (l *Log) trim() error {
	entries, err := l.read()
	if err != nil {
		return err
	}
	entries = entries[len(entries)/2:]
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), ".ask-log-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), l.path)
}

// Entries returns everything recorded, oldest first. A file that is not
// there yet is an empty record; lines that are not an entry are skipped.
func (l *Log) Entries() ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.read()
}

func (l *Log) read() ([]Entry, error) {
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var entries []Entry
	rd := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := rd.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) == nil && e.Question != "" {
				entries = append(entries, e)
			}
		}
		if err != nil {
			return entries, nil // io.EOF, or as far as the file could be read
		}
	}
}

// Clear forgets everything recorded.
func (l *Log) Clear() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Conversation is the entries of one Ask window conversation, oldest
// first, without those asked again in place of.
type Conversation struct {
	ID         string // the entries' Conversation; made up for older records
	Server, KB string // of its first entry
	Entries    []Entry
}

// Last is when the conversation was last asked something.
func (c Conversation) Last() time.Time { return c.Entries[len(c.Entries)-1].Time }

// Conversations groups entries, oldest first as Entries returns them,
// into conversations, the one asked something most recently first.
// Entries from before conversations were kept are grouped by guess: per
// server, a question asked without context begins one, and a follow-up or
// a write-up carries on the one before.
func Conversations(entries []Entry) []Conversation {
	replaced := map[string]bool{}
	for _, e := range entries {
		if e.Replaces != "" {
			replaced[e.Replaces] = true
		}
	}
	var out []*Conversation
	byID := map[string]*Conversation{}
	legacy := map[string]*Conversation{} // the open guessed one, by server
	for _, e := range entries {
		if replaced[e.ID] || e.Tidy() {
			continue
		}
		var c *Conversation
		switch {
		case e.Conversation != "":
			c = byID[e.Conversation]
			if c == nil {
				c = &Conversation{ID: e.Conversation, Server: e.Server, KB: e.KB}
				byID[e.Conversation] = c
				out = append(out, c)
			}
		case e.Context > 0 || e.Kind == KindSummary:
			c = legacy[e.Server]
		}
		if c == nil {
			id := "legacy-" + e.ID
			c = &Conversation{ID: id, Server: e.Server, KB: e.KB}
			byID[id] = c
			legacy[e.Server] = c
			out = append(out, c)
		}
		c.Entries = append(c.Entries, e)
	}
	res := make([]Conversation, len(out))
	for i, c := range out {
		res[i] = *c
	}
	slices.SortStableFunc(res, func(a, b Conversation) int { return b.Last().Compare(a.Last()) })
	return res
}
