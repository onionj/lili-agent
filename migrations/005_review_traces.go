package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

const ReviewTraceSchema = `CREATE TABLE IF NOT EXISTS agent_review_traces (
	run_id INTEGER PRIMARY KEY REFERENCES agent_review_runs(id) ON DELETE CASCADE,
	trace TEXT NOT NULL
);`

type Migration005 struct {
	BaseMigration
}

func init() {
	Register(&Migration005{BaseMigration: BaseMigration{
		Version:     "005",
		Description: "Store structured review diagnostics",
	}})
}

func (m *Migration005) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, ReviewTraceSchema)
	return err
}

func (m *Migration005) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_review_traces")
	return err
}
