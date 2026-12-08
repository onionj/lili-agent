package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

// Usage belongs to the installation and survives switching or rebuilding vector stores.
type Migration011 struct{ BaseMigration }

func init() {
	Register(&Migration011{BaseMigration{Version: "011", Description: "Track provider-reported embedding usage by model"}})
}

func (*Migration011) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agent_embedding_usage (
 model TEXT PRIMARY KEY, requests INTEGER NOT NULL, tokens INTEGER NOT NULL, unreported INTEGER NOT NULL)`)
	return err
}
func (*Migration011) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS agent_embedding_usage")
	return err
}
