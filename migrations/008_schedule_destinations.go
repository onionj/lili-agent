package migrations

import (
	"context"
	"database/sql"
	"errors"

	"github.com/onionj/lili-agent/envs"
)

type Migration008 struct{ BaseMigration }

func init() {
	Register(&Migration008{BaseMigration{Version: "008", Description: "Store channel-neutral schedule destinations"}})
}

func (*Migration008) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_schedules') WHERE name='channel')").Scan(&exists); err != nil || exists {
		return err
	}
	return migrateMessageMetadata(ctx, db, `
 ALTER TABLE agent_schedules ADD COLUMN channel TEXT NOT NULL DEFAULT 'web';
 ALTER TABLE agent_schedules ADD COLUMN destination_chat TEXT NOT NULL DEFAULT '';
 ALTER TABLE agent_schedules ADD COLUMN destination_topic TEXT NOT NULL DEFAULT '';
 UPDATE agent_schedules SET channel='telegram', destination_chat=CAST(chat_id AS TEXT),destination_topic=CASE WHEN thread_id=0 THEN '' ELSE CAST(thread_id AS TEXT) END WHERE chat_id<>0;
 ALTER TABLE agent_schedules DROP COLUMN chat_id;
 ALTER TABLE agent_schedules DROP COLUMN thread_id;`)
}
func (*Migration008) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var unsupported bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_schedules WHERE channel NOT IN ('telegram','web'))").Scan(&unsupported); err != nil {
		return err
	}
	if unsupported {
		return errors.New("cannot roll back schedule destinations while schedules use another channel")
	}
	if _, err = tx.ExecContext(ctx, `
 ALTER TABLE agent_schedules ADD COLUMN chat_id INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE agent_schedules ADD COLUMN thread_id INTEGER NOT NULL DEFAULT 0;
 UPDATE agent_schedules SET chat_id=CAST(destination_chat AS INTEGER),thread_id=CAST(destination_topic AS INTEGER) WHERE channel='telegram';
 ALTER TABLE agent_schedules DROP COLUMN destination_chat;
 ALTER TABLE agent_schedules DROP COLUMN destination_topic;
 ALTER TABLE agent_schedules DROP COLUMN channel;`); err != nil {
		return err
	}
	return tx.Commit()
}
