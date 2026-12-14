package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

type Migration012 struct{ BaseMigration }

func init() {
	Register(&Migration012{BaseMigration{Version: "012", Description: "Track schedule checks and notification delivery"}})
}

func (*Migration012) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_schedules') WHERE name='notify_on_change')").Scan(&exists); err != nil || exists {
		return err
	}
	return migrateMessageMetadata(ctx, db, `
 ALTER TABLE agent_schedules ADD COLUMN notify_on_change INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE agent_schedules ADD COLUMN last_run_failed INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE agent_schedules ADD COLUMN last_delivery TEXT NOT NULL DEFAULT '';`)
}

func (*Migration012) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	return migrateMessageMetadata(ctx, db, `
 ALTER TABLE agent_schedules DROP COLUMN last_delivery;
 ALTER TABLE agent_schedules DROP COLUMN last_run_failed;
 ALTER TABLE agent_schedules DROP COLUMN notify_on_change;`)
}
