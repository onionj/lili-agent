package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

const CurrentSessionContextSchema = `CREATE TABLE IF NOT EXISTS agent_session_prompt_context (
 session_id TEXT PRIMARY KEY, created_at DATETIME NOT NULL, language TEXT NOT NULL, origin TEXT NOT NULL DEFAULT ''
);`
const CurrentMessageSchema = `CREATE TABLE IF NOT EXISTS agent_chat_messages (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL, content TEXT NOT NULL,
 tool_calls TEXT DEFAULT '', tool_call_id TEXT DEFAULT '', created_at DATETIME NOT NULL,
 files TEXT NOT NULL DEFAULT '', prefix TEXT NOT NULL DEFAULT ''
);`

const legacyMessageMetadataSchema = `
 CREATE TABLE IF NOT EXISTS agent_message_attachments(message_id TEXT PRIMARY KEY REFERENCES agent_chat_messages(id) ON DELETE CASCADE, files TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS agent_message_prefixes(message_id TEXT PRIMARY KEY REFERENCES agent_chat_messages(id) ON DELETE CASCADE, prefix TEXT NOT NULL);
`

type Migration007 struct{ BaseMigration }

func init() {
	Register(&Migration007{BaseMigration{Version: "007", Description: "Store message metadata inline and retain session origin"}})
}

func migrateMessageMetadata(ctx context.Context, db *sql.DB, statements string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, statements); err != nil {
		return err
	}
	return tx.Commit()
}

func (*Migration007) Up(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, CurrentMessageSchema); err != nil {
		return err
	}
	for _, col := range []struct{ table, name string }{{"agent_chat_messages", "files"}, {"agent_chat_messages", "prefix"}, {"agent_session_prompt_context", "origin"}} {
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)", col.table, col.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err = tx.ExecContext(ctx, "ALTER TABLE "+col.table+" ADD COLUMN "+col.name+" TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	// A restart can replay this migration after its transaction committed but before the version was recorded.
	_, err = tx.ExecContext(ctx, legacyMessageMetadataSchema+`
 UPDATE agent_chat_messages AS m SET files=a.files FROM agent_message_attachments AS a WHERE a.message_id=m.id;
 UPDATE agent_chat_messages AS m SET prefix=p.prefix FROM agent_message_prefixes AS p WHERE p.message_id=m.id;
 DROP TABLE agent_message_attachments;
 DROP TABLE agent_message_prefixes;
 `)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (*Migration007) Down(ctx context.Context, db *sql.DB, _ *envs.Env) error {
	return migrateMessageMetadata(ctx, db, legacyMessageMetadataSchema+`
 INSERT INTO agent_message_attachments SELECT id,files FROM agent_chat_messages WHERE files<>'';
 INSERT INTO agent_message_prefixes SELECT id,prefix FROM agent_chat_messages WHERE prefix<>'';
 ALTER TABLE agent_chat_messages DROP COLUMN files;
 ALTER TABLE agent_chat_messages DROP COLUMN prefix;
 ALTER TABLE agent_session_prompt_context DROP COLUMN origin;
 `)
}
