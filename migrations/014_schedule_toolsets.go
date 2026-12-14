package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

type Migration014 struct{ BaseMigration }

func init() {
	Register(&Migration014{BaseMigration{Version: "014", Description: "Add optional schedule toolsets"}})
}
func (*Migration014) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_schedules') WHERE name='enabled_toolsets')").Scan(&exists); err != nil || exists {
		return err
	}
	_, err := db.ExecContext(ctx, "ALTER TABLE agent_schedules ADD COLUMN enabled_toolsets TEXT")
	return err
}
func (*Migration014) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	_, err := db.ExecContext(ctx, "ALTER TABLE agent_schedules DROP COLUMN enabled_toolsets")
	return err
}
