package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

// Existing schedules have no authenticated creator recorded, so their browsers
// start anonymously even when a chat has a saved sign-in.
type Migration013 struct{ BaseMigration }

func init() {
	Register(&Migration013{BaseMigration{Version: "013", Description: "Scope browser sign-ins to authorized schedules"}})
}
func (*Migration013) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_schedules') WHERE name='allow_browser_profile')").Scan(&exists); err != nil || exists {
		return err
	}
	_, err := db.ExecContext(ctx, "ALTER TABLE agent_schedules ADD COLUMN allow_browser_profile INTEGER NOT NULL DEFAULT 0")
	return err
}
func (*Migration013) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "ALTER TABLE agent_schedules DROP COLUMN allow_browser_profile")
	return err
}
