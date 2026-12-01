package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

const ReviewRunsSchema = `CREATE TABLE IF NOT EXISTS agent_review_runs (
	id INTEGER PRIMARY KEY,
	session_id TEXT NOT NULL,
	created_at DATETIME NOT NULL,
	scope INTEGER NOT NULL,
	outcome TEXT NOT NULL DEFAULT 'unfinished',
	calls INTEGER NOT NULL DEFAULT 0,
	tokens INTEGER NOT NULL DEFAULT 0,
	changes TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX IF NOT EXISTS idx_review_runs_session ON agent_review_runs(session_id,id);`

type Migration004 struct {
	BaseMigration
}

func init() {
	Register(&Migration004{BaseMigration: BaseMigration{
		Version:     "004",
		Description: "Record background learning runs and their applied changes",
	}})
}

func (m *Migration004) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, ReviewRunsSchema)
	return err
}

func (m *Migration004) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_review_runs")
	return err
}
