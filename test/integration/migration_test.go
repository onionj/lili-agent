package integration

import (
	"context"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/test/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistoryRecallUpgradesVersion009(t *testing.T) {
	ctx := t.Context()
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	defer db.Close(context.Background())
	cfg := &envs.Env{}
	for _, migration := range migrations.GetAll() {
		if migration.GetVersion() == "010" {
			break
		}
		require.NoError(t, migration.Up(ctx, db.SQL, cfg))
	}
	var origins int
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('agent_memories')
		WHERE name IN ('source_message_id', 'source_message_number')`).Scan(&origins))
	require.Zero(t, origins)
	_, err = db.SQL.ExecContext(ctx, `
		INSERT INTO agent_chat_messages(id,session_id,role,content,created_at)
		VALUES ('legacy-message','legacy-chat','user','Lantern launch date',CURRENT_TIMESTAMP);
		INSERT INTO agent_memories(id,content,created_at,source_session)
		VALUES ('legacy-fact','Launch note',CURRENT_TIMESTAMP,'legacy-chat');`)
	require.NoError(t, err)
	migration := &migrations.Migration010{}
	require.NoError(t, migration.Up(ctx, db.SQL, cfg))
	require.NoError(t, migration.Up(ctx, db.SQL, cfg), "migration is safe to replay")
	var id string
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT message_id FROM agent_history_fts
		WHERE agent_history_fts MATCH 'body : lantern'`).Scan(&id))
	require.Equal(t, "legacy-message", id)
	var session, message string
	var number int
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT source_session,source_message_id,source_message_number
		FROM agent_memories WHERE id='legacy-fact'`).Scan(&session, &message, &number))
	require.Equal(t, "legacy-chat", session)
	require.Empty(t, message)
	require.Zero(t, number)
}

func TestExistingScheduleInheritsAllAvailableToolsAfterUpgrade(t *testing.T) {
	ctx := t.Context()
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	defer db.Close(context.Background())
	cfg := &envs.Env{}
	for _, migration := range migrations.GetAll() {
		if migration.GetVersion() == "012" {
			_, err = db.SQL.ExecContext(ctx, `INSERT INTO agent_schedules
				(id, name, session_id, task_prompt, cron_expr, is_recurring, created_at, updated_at, next_run_at)
				VALUES ('legacy', 'daily-check', 'chat-old', 'check reports', '@daily', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, datetime('now','-1 hour'))`)
			require.NoError(t, err)
		}
		require.NoError(t, migration.Up(ctx, db.SQL, cfg))
	}
	manager := scheduler.NewManager(db.SQL)
	due, err := manager.GetDueJobs(ctx)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Nil(t, due[0].EnabledToolsets)
	for _, tool := range []string{"browser", "run_code", "file_ops", "manage_memory", "future_tool"} {
		require.True(t, due[0].EnabledToolsets.Allows(tool), tool)
	}
	require.NoError(t, manager.UpdateToolsets(ctx, "legacy", "chat-old", scheduler.Toolsets{}))
	require.NoError(t, (&migrations.Migration014{}).Up(ctx, db.SQL, cfg))
	due, err = manager.GetDueJobs(ctx)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.False(t, due[0].EnabledToolsets.Allows("browser"))
}

func TestInitialMigration(t *testing.T) {
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	defer db.Close(context.Background())

	ctx := context.Background()
	manager := database.NewMigrationManager(db.SQL, testutil.NewTestLogger())
	env := &envs.Env{}
	applied, err := manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	versions := []string{"001", "002", "003", "004", "005", "006", "007", "008", "009", "010", "011", "012", "013", "014", "015", "016"}
	require.Equal(t, versions, applied)

	admin, err := db.Roles.GetByName(ctx, "admin")
	require.NoError(t, err)
	assert.ElementsMatch(t, types.AllPermissions, admin.Permissions)

	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Empty(t, applied)

	for _, version := range []string{"016", "015", "014", "013", "012", "011", "010"} {
		rolledBack, err := manager.Rollback(ctx, env)
		require.NoError(t, err)
		require.Equal(t, version, rolledBack)
	}

	_, err = db.SQL.ExecContext(ctx, `INSERT INTO agent_session_memory_snapshots(session_id, facts, last_user_activity_ms)
		VALUES ('fixture', '["Pinned fixture"]', 123)`)
	require.NoError(t, err)
	_, err = db.SQL.ExecContext(ctx, `INSERT INTO agent_chat_messages(id,session_id,role,content,created_at,files,prefix) VALUES('m','s','user','text',CURRENT_TIMESTAMP,'[{"name":"attachment"}]','timestamp')`)
	require.NoError(t, err)
	// The migration manager records the version after the schema transaction commits.
	_, err = db.SQL.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version IN ('007','008','009')")
	require.NoError(t, err)
	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Equal(t, []string{"007", "008", "009", "010", "011", "012", "013", "014", "015", "016"}, applied)
	var messageID string
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT message_id FROM agent_history_fts
		WHERE agent_history_fts MATCH 'body : text'`).Scan(&messageID))
	require.Equal(t, "m", messageID)

	for _, version := range []string{"016", "015", "014", "013", "012", "011", "010", "009", "008", "007"} {
		rolledBack, err := manager.Rollback(ctx, env)
		require.NoError(t, err)
		require.Equal(t, version, rolledBack)
	}

	var prefix, files string
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT p.prefix,a.files FROM agent_message_prefixes p JOIN agent_message_attachments a USING(message_id) WHERE message_id='m'`).Scan(&prefix, &files))
	require.Equal(t, "timestamp", prefix)
	require.Equal(t, `[{"name":"attachment"}]`, files)
	_, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT prefix,files FROM agent_chat_messages WHERE id='m'`).Scan(&prefix, &files))
	require.Equal(t, "timestamp", prefix)
	require.Equal(t, `[{"name":"attachment"}]`, files)
	for _, version := range []string{"016", "015", "014", "013", "012", "011", "010", "009", "008"} {
		rolledBack, err := manager.Rollback(ctx, env)
		require.NoError(t, err)
		require.Equal(t, version, rolledBack)
	}
	rolledBack, err := manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "007", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "006", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "005", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "004", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "003", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "002", rolledBack)
	var facts string
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT facts FROM agent_session_memory_snapshots WHERE session_id='fixture'`).Scan(&facts))
	require.Equal(t, `["Pinned fixture"]`, facts)
	var hasActivityColumn bool
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_session_memory_snapshots')
		WHERE name = 'last_user_activity_ms')`).Scan(&hasActivityColumn))
	require.False(t, hasActivityColumn)

	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "001", rolledBack)
	var remaining int
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema
		WHERE type = 'table' AND name NOT IN ('schema_migrations','agent_chat_messages')`).Scan(&remaining))
	require.Zero(t, remaining)

	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Equal(t, versions, applied)
}
