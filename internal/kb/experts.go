package kb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// WorkKindQuestion is the work-item kind of a question somebody asked
// because the knowledge base had no answer. Unlike the compaction kinds it is
// written by a caller, not derived by a scan.
const WorkKindQuestion = "question"

// Expert is a client a human registered as able to reach the sources for a
// namespace, or for one library in it. It routes open questions; it is not a
// permission.
type Expert struct {
	ID        string    `json:"id"`
	Namespace string    `json:"namespace"`
	Library   string    `json:"library,omitempty"`
	Actor     string    `json:"actor"`
	Sources   string    `json:"sources,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// AddExpert registers actor for a namespace (an empty library means all of it).
// Registering the same triple again updates the sources text.
func (s *Store) AddExpert(ctx context.Context, ns, library, actor, sources, by, channel string) (*Expert, error) {
	ns, library, actor = strings.TrimSpace(ns), strings.TrimSpace(library), strings.TrimSpace(actor)
	if ns == "" || actor == "" {
		return nil, errors.New("an expert needs a namespace and an actor (the client name)")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	nowMs := s.now().UnixMilli()
	if err := ensureNamespace(ctx, tx, ns, nowMs); err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	if _, err := tx.ExecContext(ctx, `INSERT INTO experts(id, namespace, library, actor, sources, created_at, created_by) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(namespace, library, actor) DO UPDATE SET sources = excluded.sources`, id, ns, library, actor, sources, nowMs, by); err != nil {
		return nil, err
	}
	var e Expert
	var created int64
	if err := tx.QueryRowContext(ctx, `SELECT id, namespace, library, actor, sources, created_at FROM experts WHERE namespace = ? AND library = ? AND actor = ?`, ns, library, actor).Scan(&e.ID, &e.Namespace, &e.Library, &e.Actor, &e.Sources, &created); err != nil {
		return nil, err
	}
	e.CreatedAt = time.UnixMilli(created).UTC()
	if err := writeAudit(ctx, tx, s.metrics, nowMs, by, channel, "expert_add", "memo://ns/"+ns, map[string]any{"actor": actor, "library": library, "sources": sources}); err != nil {
		return nil, err
	}
	return &e, tx.Commit()
}

// RemoveExpert deletes a registration.
func (s *Store) RemoveExpert(ctx context.Context, ns, library, actor, by, channel string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM experts WHERE namespace = ? AND library = ? AND actor = ?`, ns, library, actor)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("expert %s for namespace %s: %w", actor, ns, ErrNotFound)
	}
	if err := writeAudit(ctx, tx, s.metrics, s.now().UnixMilli(), by, channel, "expert_remove", "memo://ns/"+ns, map[string]any{"actor": actor, "library": library}); err != nil {
		return err
	}
	return tx.Commit()
}

// ListExperts lists registrations, for one namespace or, with an empty ns, for all.
func (s *Store) ListExperts(ctx context.Context, ns string) ([]Expert, error) {
	q := `SELECT id, namespace, library, actor, sources, created_at FROM experts`
	var args []any
	if ns != "" {
		q += ` WHERE namespace = ?`
		args = append(args, ns)
	}
	q += ` ORDER BY namespace, library, actor`
	return s.scanExperts(ctx, q, args...)
}

// ExpertsFor returns the experts a question in ns about library goes to:
// those registered for the whole namespace, and those registered for that
// library. A question that names no library goes to every expert of the
// namespace.
func (s *Store) ExpertsFor(ctx context.Context, ns, library string) ([]Expert, error) {
	if library == "" {
		return s.ListExperts(ctx, ns)
	}
	return s.scanExperts(ctx, `SELECT id, namespace, library, actor, sources, created_at FROM experts WHERE namespace = ? AND library IN ('', ?) ORDER BY library DESC, actor`, ns, library)
}

func (s *Store) scanExperts(ctx context.Context, q string, args ...any) ([]Expert, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Expert
	for rows.Next() {
		var e Expert
		var created int64
		if err := rows.Scan(&e.ID, &e.Namespace, &e.Library, &e.Actor, &e.Sources, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// MergeWorkItem opens an item, or changes the payload of the one already open
// for the same kind and subject, in one transaction. merge receives the open
// item's payload (nil when there is none) and returns the payload to store.
// UpsertWorkItem replaces a payload outright; this is for items people add
// to, such as a question that is asked again.
func (s *Store) MergeWorkItem(ctx context.Context, ns, kind, subject string, merge func(old []byte) (any, error)) (*WorkItem, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	var id, old string
	err = tx.QueryRowContext(ctx, `SELECT id, payload_json FROM work_items WHERE kind = ? AND subject = ? AND state = 'open'`, kind, subject).Scan(&id, &old)
	created := errors.Is(err, sql.ErrNoRows)
	if err != nil && !created {
		return nil, false, err
	}
	var prev []byte
	if !created {
		prev = []byte(old)
	}
	payload, err := merge(prev)
	if err != nil {
		return nil, false, err
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	nowMs := s.now().UnixMilli()
	if created {
		if err := ensureNamespace(ctx, tx, ns, nowMs); err != nil {
			return nil, false, err
		}
		id = uuid.Must(uuid.NewV7()).String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO work_items(id, namespace, kind, subject, payload_json, state, created_at) VALUES (?,?,?,?,?,'open',?)`, id, ns, kind, subject, string(b), nowMs); err != nil {
			return nil, false, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE work_items SET payload_json = ? WHERE id = ?`, string(b), id); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	if created {
		s.metrics.workItems.With(kind, "created").Inc()
	}
	w, err := s.ReadWorkItem(ctx, id)
	return w, created, err
}

// LastClosedWorkItem returns the most recently closed item of a kind and
// subject in the given state, or ErrNotFound.
func (s *Store) LastClosedWorkItem(ctx context.Context, kind, subject, state string) (*WorkItem, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM work_items WHERE kind = ? AND subject = ? AND state = ? ORDER BY decided_at DESC, id DESC LIMIT 1`, kind, subject, state).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("work item %s %q: %w", kind, subject, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return s.ReadWorkItem(ctx, id)
}

// Audit writes one audit row outside any other write: for events that have no
// record of their own to carry it, such as a question being asked or answered.
func (s *Store) Audit(ctx context.Context, actor, channel, op, target string, detail map[string]any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeAudit(ctx, tx, s.metrics, s.now().UnixMilli(), actor, channel, op, target, detail); err != nil {
		return err
	}
	return tx.Commit()
}
