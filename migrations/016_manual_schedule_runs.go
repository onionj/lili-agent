package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

type Migration016 struct{ BaseMigration }

func init() {
	Register(&Migration016{BaseMigration{Version: "016", Description: "Store manual schedule results for the requesting conversation"}})
}

func (*Migration016) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agent_schedule_runs (
		id TEXT PRIMARY KEY,
		job_name TEXT NOT NULL,
		request_session TEXT NOT NULL,
		status TEXT NOT NULL,
		output TEXT NOT NULL DEFAULT '',
		truncated INTEGER NOT NULL DEFAULT 0,
		started_at DATETIME NOT NULL,
		finished_at DATETIME
	)`)
	return err
}

func (*Migration016) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_schedule_runs")
	return err
}
