package integration

import (
	"context"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/test/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitialMigration(t *testing.T) {
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	defer db.Close(context.Background())

	ctx := context.Background()
	manager := database.NewMigrationManager(db.SQL, testutil.NewTestLogger())
	env := &envs.Env{}
	applied, err := manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Equal(t, []string{"001", "002", "003", "004", "005", "006", "007", "008", "009"}, applied)

	admin, err := db.Roles.GetByName(ctx, "admin")
	require.NoError(t, err)
	assert.ElementsMatch(t, types.AllPermissions, admin.Permissions)

	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Empty(t, applied)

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
	require.Equal(t, []string{"007", "008", "009"}, applied)
	rolledBack, err := manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "009", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "008", rolledBack)
	rolledBack, err = manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "007", rolledBack)
	var prefix, files string
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT p.prefix,a.files FROM agent_message_prefixes p JOIN agent_message_attachments a USING(message_id) WHERE message_id='m'`).Scan(&prefix, &files))
	require.Equal(t, "timestamp", prefix)
	require.Equal(t, `[{"name":"attachment"}]`, files)
	_, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT prefix,files FROM agent_chat_messages WHERE id='m'`).Scan(&prefix, &files))
	require.Equal(t, "timestamp", prefix)
	require.Equal(t, `[{"name":"attachment"}]`, files)
	for _, version := range []string{"009", "008"} {
		rolledBack, err = manager.Rollback(ctx, env)
		require.NoError(t, err)
		require.Equal(t, version, rolledBack)
	}
	rolledBack, err = manager.Rollback(ctx, env)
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
	require.Equal(t, []string{"001", "002", "003", "004", "005", "006", "007", "008", "009"}, applied)
}
