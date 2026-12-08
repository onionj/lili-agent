package migrations

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/historyindex"
	"github.com/onionj/lili-agent/internal/memoryindex"
)

type Migration010 struct{ BaseMigration }

func init() {
	Register(&Migration010{BaseMigration{Version: "010", Description: "Index conversation messages and record memory origins"}})
}

func (*Migration010) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := memoryindex.AddOriginColumns(ctx, tx); err != nil {
		return fmt.Errorf("add memory origin columns: %w", err)
	}
	if err := historyindex.EnsureTx(ctx, tx); err != nil {
		return fmt.Errorf("index conversation history: %w", err)
	}
	return tx.Commit()
}

func (*Migration010) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	// Older versions ignore the message anchor columns. Keep their data across rollbacks.
	return historyindex.Drop(ctx, db)
}
