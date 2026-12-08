// Package vector manages the independent schema of vectors.sqlite.
// Append each migration in version order. Never reorder or edit a released step.
package vector

import (
	"context"
	"database/sql"
	"fmt"
)

var steps = []string{initialSchema, documentVectors, indexIdentity, historyPassageVectors}

func LatestVersion() int { return len(steps) }

func Migrate(ctx context.Context, db *sql.DB) error {
	return apply(ctx, db, steps)
}

func apply(ctx context.Context, db *sql.DB, steps []string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 0 || version > len(steps) {
		return fmt.Errorf("unsupported vector schema version %d (latest %d)", version, len(steps))
	}
	for i := version; i < len(steps); i++ {
		if _, err := tx.ExecContext(ctx, steps[i]); err != nil {
			return fmt.Errorf("vector migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
