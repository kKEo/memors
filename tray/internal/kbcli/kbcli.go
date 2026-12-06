// Package kbcli runs memors-mcp commands against one knowledge base and
// reads their --json output. It is how MemoRS Tray does what a person does
// to a knowledge base: ingest their own files, decide a work item, promote
// a fact. Those go through the command line because the command line is the
// human channel; a tool call may not raise trust or override a record a
// person vouched for.
//
// The JSON shapes are memors-mcp's (internal/cli, internal/kb,
// internal/compact), mirrored here field by field: those packages bring the
// database with them, which memors-tray does not link.
package kbcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kKEo/memors/tray/internal/config"
)

// Client runs memors-mcp for one knowledge base.
type Client struct {
	Bin  string            // the memors-mcp executable
	Home string            // MEMORS_HOME
	KB   string            // MEMORS_KB
	Base []string          // the environment to start from (os.Environ)
	Env  map[string]string // tray.json's settings for this knowledge base's server, such as MEMORS_MODEL
}

// Timeouts: reading is quick; a write may wait for the server's own writes
// and load the embedding model.
const (
	readTimeout  = 20 * time.Second
	writeTimeout = 2 * time.Minute
)

// Namespace is what is left to tidy in one namespace (`tidy --json`).
type Namespace struct {
	Namespace string         `json:"namespace"`
	Open      map[string]int `json:"open"`     // open work items by kind, as last scanned
	Findings  map[string]int `json:"findings"` // lint findings by kind
	Facts     map[string]int `json:"facts"`    // live facts by trust
}

// The work-item kinds. A model can write the first group; a person decides
// the second.
var (
	WriterKinds   = []string{"page", "stale", "outline", "topic", "overview"}
	DecisionKinds = []string{"conflict", "merge", "duplicate"}
)

// Count sums the open items of kinds.
func (n Namespace) Count(kinds []string) int {
	total := 0
	for _, k := range kinds {
		total += n.Open[k]
	}
	return total
}

// Item is an open work item (`compact --json`).
type Item struct {
	ID        string          `json:"id"`
	Namespace string          `json:"namespace"`
	Kind      string          `json:"kind"`
	Subject   string          `json:"subject"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// Passage is a passage shown next to what cites it.
type Passage struct {
	URI      string `json:"uri"`
	Document string `json:"document"`
	Title    string `json:"title"`
	Section  string `json:"section,omitempty"`
	Text     string `json:"text"`
}

// Listing is the open work items, with the passages behind conflicts.
type Listing struct {
	Items    []Item             `json:"items"`
	Evidence map[string]Passage `json:"evidence"`
}

// Fact is a recorded fact.
type Fact struct {
	ID          string     `json:"id"`
	URI         string     `json:"uri"`
	Namespace   string     `json:"namespace"`
	Statement   string     `json:"statement"`
	About       []string   `json:"about,omitempty"`
	ValidFrom   *time.Time `json:"valid_from,omitempty"`
	ValidTo     *time.Time `json:"valid_to,omitempty"`
	RecordedAt  time.Time  `json:"recorded_at"`
	EvidenceURI string     `json:"evidence_uri,omitempty"`
	Trust       string     `json:"trust"`
	Origin      string     `json:"origin"`
	Evidence    *Passage   `json:"evidence,omitempty"`
}

// Entity is a named thing in the graph.
type Entity struct {
	ID        string `json:"id"`
	URI       string `json:"uri"`
	Canonical string `json:"canonical"`
	Type      string `json:"type"`
}

// Conflict is the payload of a conflict item: two live facts about one
// subject that disagree.
type Conflict struct {
	Subject Entity `json:"subject"`
	A       Fact   `json:"a"`
	B       Fact   `json:"b"`
	Reason  string `json:"reason"`
	Rule    string `json:"rule"` // what the server would decide
}

// Merge is the payload of a merge item: two names that may be one thing.
type Merge struct {
	Candidate struct {
		A      Entity  `json:"a"`
		B      Entity  `json:"b"`
		Score  float64 `json:"score"`
		Reason string  `json:"reason"`
	} `json:"candidate"`
}

// Chunk is a passage in a duplicate item.
type Chunk struct {
	URI   string `json:"uri"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// Duplicate is the payload of a duplicate item: two near-identical
// passages from different documents.
type Duplicate struct {
	A       Chunk   `json:"a"`
	B       Chunk   `json:"b"`
	Jaccard float64 `json:"jaccard"`
}

// Decision is what a person decided about one work item.
type Decision struct {
	Keep   string // conflict: the memo://fact/ address to keep
	Accept *bool  // merge: true to merge the names, false to keep them apart
	Skip   bool   // close the item without doing anything
	// Reviewed closes a duplicate item as seen: duplicates are recorded,
	// never deleted.
	Reviewed bool
	Reason   string
}

// Report is what came of a decision (`submit --json`).
type Report struct {
	ItemID   string   `json:"item_id"`
	Kind     string   `json:"kind"`
	Applied  bool     `json:"applied"`
	Note     string   `json:"note,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// TrustResult is one address's outcome of a promotion.
type TrustResult struct {
	URI     string `json:"uri"`
	From    string `json:"from,omitempty"`
	To      string `json:"to"`
	Applied bool   `json:"applied"`
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
}

// IngestLine is one file's outcome of an ingest.
type IngestLine struct {
	Path      string `json:"path"`
	URI       string `json:"uri,omitempty"`        // memo://doc/<id>
	SourceURI string `json:"source_uri,omitempty"` // file://<path>
	Status    string `json:"status"`               // new | revised | unchanged | skipped | error
	Revision  int    `json:"revision,omitempty"`
	Chunks    int    `json:"chunks,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
}

// IngestSummary is the totals of an ingest.
type IngestSummary struct {
	Summary   bool `json:"summary"`
	Written   int  `json:"written"`
	Unchanged int  `json:"unchanged"`
	Skipped   int  `json:"skipped"`
	Pages     int  `json:"derived_pages"`
	Failed    int  `json:"failed"`
	Pending   int  `json:"pending"`
}

// IngestOptions say what an ingest takes from a folder.
type IngestOptions struct {
	Namespace string
	Tags      []string
	Exts      []string // file extensions; nil means memors-mcp's default
	MaxBytes  int64    // skip larger files; 0 means no limit
}

// env is the command's environment: the inherited one without anything
// that selects another knowledge base, then this one, then tray.json's
// settings, as the server memors-tray starts for it gets them.
func (c *Client) env() []string {
	var env []string
	for _, kv := range c.Base {
		k, _, _ := strings.Cut(kv, "=")
		if _, override := c.Env[k]; !override && !config.Reserved(k) {
			env = append(env, kv)
		}
	}
	env = append(env, "MEMORS_HOME="+c.Home, "MEMORS_KB="+c.KB)
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		if !config.Reserved(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, k+"="+c.Env[k])
	}
	return env
}

// maxOutput bounds what is read of one command's JSON.
const maxOutput = 32 << 20

// run runs one command and returns its standard output. A command that
// fails after printing JSON (trust promote with one bad address) returns
// both the output and the error.
func (c *Client) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	if c.Bin == "" {
		return nil, errors.New("memors-mcp is not installed")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Env = c.env()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{w: &out, left: maxOutput}, &limited{w: &errOut, left: 64 << 10}
	err := cmd.Run()
	if err != nil {
		err = failure(ctx, args[0], err, errOut.String())
	}
	return out.Bytes(), err
}

// TooOld is the failure of a command or a flag that the installed
// memors-mcp does not have: it is older than what calls it. Detail is what
// memors-mcp said.
type TooOld struct{ Detail string }

func (e *TooOld) Error() string { return e.Detail }

// failure words a failed command as its last line of standard error, which
// is where memors-mcp says what went wrong.
func failure(ctx context.Context, what string, err error, stderr string) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("memors-mcp %s took too long and was stopped", what)
	case ctx.Err() != nil:
		return ctx.Err()
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	// A memors-mcp from before the command or the flag existed answers
	// with its usage text; the reason is the line that names what it does
	// not know, not the last line of the usage.
	for _, l := range lines {
		l = strings.TrimPrefix(strings.TrimSpace(l), "fatal: ")
		if strings.HasPrefix(l, "unknown command ") || strings.HasPrefix(l, "flag provided but not defined") {
			return &TooOld{Detail: "memors-mcp " + what + ": " + l}
		}
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	last = strings.TrimPrefix(last, "fatal: ")
	if last == "" {
		return fmt.Errorf("memors-mcp %s: %w", what, err)
	}
	return fmt.Errorf("memors-mcp %s: %s", what, last)
}

// limited keeps the first left bytes written to it and drops the rest.
type limited struct {
	w    *bytes.Buffer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if n := min(len(p), l.left); n > 0 {
		l.w.Write(p[:n])
		l.left -= n
	}
	return len(p), nil
}

// Summary counts what is left to tidy, per namespace. It changes nothing.
func (c *Client) Summary(ctx context.Context) ([]Namespace, error) {
	out, err := c.run(ctx, readTimeout, "tidy", "--json")
	if err != nil {
		return nil, err
	}
	var res struct {
		Namespaces []Namespace `json:"namespaces"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("memors-mcp tidy: unexpected output: %w", err)
	}
	return res.Namespaces, nil
}

// Items lists a namespace's open work items of kinds (all kinds when
// empty). With scan the knowledge base is scanned for new items first,
// which writes them; without, nothing is written.
func (c *Client) Items(ctx context.Context, ns string, kinds []string, scan bool) (Listing, error) {
	args := []string{"compact", "--json", "--evidence"}
	timeout := readTimeout
	if scan {
		timeout = writeTimeout
	} else {
		args = append(args, "--no-scan")
	}
	if ns != "" {
		args = append(args, "--ns", ns)
	}
	if len(kinds) > 0 {
		args = append(args, "--kinds", strings.Join(kinds, ","))
	}
	out, err := c.run(ctx, timeout, args...)
	if err != nil {
		return Listing{}, err
	}
	var l Listing
	if err := json.Unmarshal(out, &l); err != nil {
		return Listing{}, fmt.Errorf("memors-mcp compact: unexpected output: %w", err)
	}
	return l, nil
}

// Submit records a person's decision about one work item.
func (c *Client) Submit(ctx context.Context, id string, d Decision) (Report, error) {
	args := []string{"submit", id, "--json"}
	switch {
	case d.Skip:
		args = append(args, "--skip")
	case d.Keep != "":
		args = append(args, "--keep", d.Keep)
	case d.Accept != nil && *d.Accept:
		args = append(args, "--accept")
	case d.Accept != nil:
		args = append(args, "--reject")
	case d.Reviewed:
	default:
		return Report{}, errors.New("no decision given")
	}
	if d.Reason != "" {
		args = append(args, "--reason", d.Reason)
	}
	out, err := c.run(ctx, writeTimeout, args...)
	if err != nil {
		return Report{}, err
	}
	var rep Report
	if err := json.Unmarshal(out, &rep); err != nil {
		return Report{}, fmt.Errorf("memors-mcp submit: unexpected output: %w", err)
	}
	return rep, nil
}

// Facts lists a namespace's live facts at trust, newest first, each with
// the passage it cites.
func (c *Client) Facts(ctx context.Context, ns, trust string, limit, offset int) ([]Fact, error) {
	args := []string{"facts", "ls", "--json", "--evidence", "--limit", strconv.Itoa(limit), "--offset", strconv.Itoa(offset)}
	if ns != "" {
		args = append(args, "--ns", ns)
	}
	if trust != "" {
		args = append(args, "--trust", trust)
	}
	out, err := c.run(ctx, readTimeout, args...)
	if err != nil {
		return nil, err
	}
	var facts []Fact
	if err := json.Unmarshal(out, &facts); err != nil {
		return nil, fmt.Errorf("memors-mcp facts: unexpected output: %w", err)
	}
	return facts, nil
}

// Promote raises the records at uris to trust to, leaving alone any that
// is not at ifTrust now. The result has one entry per address; the error
// is set when the command could not run at all.
func (c *Client) Promote(ctx context.Context, uris []string, to, ifTrust string) ([]TrustResult, error) {
	if len(uris) == 0 {
		return nil, nil
	}
	args := append([]string{"trust", "promote"}, uris...)
	args = append(args, "--to", to, "--json")
	if ifTrust != "" {
		args = append(args, "--if-trust", ifTrust)
	}
	out, err := c.run(ctx, writeTimeout, args...)
	var res []TrustResult
	if jsonErr := json.Unmarshal(out, &res); jsonErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("memors-mcp trust: unexpected output: %w", jsonErr)
	}
	return res, nil // a failed address is in its own result
}

// Forget retires a document or a fact, with the reason anyone who reads its
// address later is shown. It is the person's to do: a tool call may forget
// only what an agent wrote.
func (c *Client) Forget(ctx context.Context, uri, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("a reason is needed to forget something")
	}
	_, err := c.run(ctx, writeTimeout, "forget", uri, "--reason", reason)
	return err
}

// Ingest stores the files of dir as the person's own documents, calling
// onLine for each file as it is done. Files that were stored before and
// did not change are reported as unchanged and written nowhere. It runs
// until the folder is done or ctx ends; it has no time limit of its own.
func (c *Client) Ingest(ctx context.Context, dir string, o IngestOptions, onLine func(IngestLine)) (IngestSummary, error) {
	if c.Bin == "" {
		return IngestSummary{}, errors.New("memors-mcp is not installed")
	}
	args := []string{"ingest", dir, "--json", "--keep-going"}
	if o.Namespace != "" {
		args = append(args, "--ns", o.Namespace)
	}
	if len(o.Tags) > 0 {
		args = append(args, "--tags", strings.Join(o.Tags, ","))
	}
	if len(o.Exts) > 0 {
		args = append(args, "--ext", strings.Join(o.Exts, ","))
	}
	if o.MaxBytes > 0 {
		args = append(args, "--max-bytes", strconv.FormatInt(o.MaxBytes, 10))
	}
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Env = c.env()
	cmd.WaitDelay = 5 * time.Second
	var errOut bytes.Buffer
	cmd.Stderr = &limited{w: &errOut, left: 64 << 10}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return IngestSummary{}, err
	}
	if err := cmd.Start(); err != nil {
		return IngestSummary{}, err
	}
	var sum IngestSummary
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		raw := sc.Bytes()
		var probe struct {
			Summary bool `json:"summary"`
		}
		if json.Unmarshal(raw, &probe) != nil {
			continue // not a line of ours
		}
		if probe.Summary {
			_ = json.Unmarshal(raw, &sum)
			continue
		}
		var line IngestLine
		if json.Unmarshal(raw, &line) == nil && onLine != nil {
			onLine(line)
		}
	}
	err = cmd.Wait()
	if sum.Summary {
		return sum, nil // files that failed are counted and were reported one by one
	}
	if err == nil {
		err = errors.New("no summary")
	}
	return sum, failure(ctx, "ingest", err, errOut.String())
}
