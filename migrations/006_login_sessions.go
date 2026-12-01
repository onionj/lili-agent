package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

const loginSessionSchema = `CREATE TABLE login_sessions (
 id INTEGER PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 access_hash BLOB UNIQUE NOT NULL, refresh_hash BLOB UNIQUE NOT NULL, expires INTEGER NOT NULL
);
CREATE INDEX login_sessions_user ON login_sessions(user_id,id);
`

type Migration006 struct {
	BaseMigration
}

func init() {
	Register(&Migration006{BaseMigration: BaseMigration{
		Version:     "006",
		Description: "Track independent panel logins",
	}})
}

func (m *Migration006) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, loginSessionSchema)
	return err
}

func (m *Migration006) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "DROP TABLE login_sessions")
	return err
}
