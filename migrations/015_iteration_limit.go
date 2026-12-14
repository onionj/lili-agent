package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

type Migration015 struct{ BaseMigration }

func init() {
	Register(&Migration015{BaseMigration{Version: "015", Description: "Raise existing positive tool iteration limits below 1000"}})
}

func (*Migration015) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, `
		UPDATE agent_settings
		SET value = '1000', updated_at = CURRENT_TIMESTAMP
		WHERE key = 'max_tool_iterations'
		  AND value NOT GLOB '*[^0-9]*'
		  AND CAST(value AS INTEGER) BETWEEN 1 AND 999
	`)
	return err
}

func (*Migration015) Down(context.Context, *sql.DB, *envs.Env) error {
	// The old value cannot be distinguished from subsequent settings edits.
	return nil
}
