package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

const SessionPromptContextSchema = `CREATE TABLE IF NOT EXISTS agent_session_prompt_context (
	session_id TEXT PRIMARY KEY,
	created_at DATETIME NOT NULL,
	language TEXT NOT NULL
);`

type Migration003 struct {
	BaseMigration
}

func init() {
	Register(&Migration003{BaseMigration: BaseMigration{
		Version:     "003",
		Description: "Preserve the session date and calendar in model prompts",
	}})
}

func (m *Migration003) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, SessionPromptContextSchema)
	return err
}

func (m *Migration003) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_session_prompt_context")
	return err
}
