package kb

import (
	"context"
	"database/sql"
	"fmt"
)

// schemaV7 is migration 7: the experts a human registered.
//
// An expert is a client name that can reach the sources for a namespace (and
// optionally one library in it). The row routes open questions to that
// client; it grants no authority and no trust, because a client name is
// self-declared. library is the empty string for "the whole namespace", not NULL, so the
// unique index treats two such rows as the same registration.
const schemaV7 = `
CREATE TABLE experts (
    id         TEXT PRIMARY KEY,
    namespace  TEXT NOT NULL REFERENCES namespaces(name),
    library    TEXT NOT NULL DEFAULT '',
    actor      TEXT NOT NULL,
    sources    TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    created_by TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX experts_unique ON experts(namespace, library, actor);
`

func migrateV7(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, schemaV7); err != nil {
		return fmt.Errorf("create experts: %w", err)
	}
	return nil
}
