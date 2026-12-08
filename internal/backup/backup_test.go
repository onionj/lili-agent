package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/backup"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func seedDatabase(t *testing.T, path, message string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA journal_mode=WAL")
	require.NoError(t, err)
	store, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	require.NoError(t, store.AddMessage(context.Background(), "chat-1", llm.Message{Role: llm.RoleUser, Content: message}))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func readMessage(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	var message string
	require.NoError(t, db.QueryRow("SELECT content FROM agent_chat_messages").Scan(&message))
	return message
}

func TestRestoreMigratesBackupAndPreservesActiveDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	active := filepath.Join(dir, "active.db")
	incoming := filepath.Join(dir, "old.db")
	activeDB := seedDatabase(t, active, "current")
	seedDatabase(t, incoming, "from backup")
	workspaceFile := filepath.Join(dir, "user-file.txt")
	require.NoError(t, os.WriteFile(workspaceFile, []byte("keep"), 0600))

	var archive bytes.Buffer
	require.NoError(t, backup.CreateZip(ctx, incoming, &archive))
	preview, err := backup.Stage(ctx, active, &archive)
	require.NoError(t, err)
	require.Equal(t, 1, preview.Chats)
	require.Equal(t, 1, preview.Messages)
	require.Positive(t, preview.Behind)
	require.Equal(t, "current", readMessage(t, active))

	require.NoError(t, backup.Confirm(ctx, active, preview.ID))
	require.Equal(t, "current", readMessage(t, active))
	require.NoError(t, activeDB.Close())

	recovery, err := backup.ApplyPending(ctx, &envs.Env{DBPath: active}, logger.NewDefault())
	require.NoError(t, err)
	require.Equal(t, "current", readMessage(t, recovery))
	require.Equal(t, "from backup", readMessage(t, active))
	restored, err := sql.Open("sqlite", active)
	require.NoError(t, err)
	defer restored.Close()
	store, err := agent.NewSessionStore(restored)
	require.NoError(t, err)
	hits, err := store.SearchSessionMessages(ctx, "backup", "", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "from backup", hits[0].Snippet)
	unchanged, err := os.ReadFile(workspaceFile)
	require.NoError(t, err)
	require.Equal(t, "keep", string(unchanged))

	var migratedArchive bytes.Buffer
	require.NoError(t, backup.CreateZip(ctx, active, &migratedArchive))
	migrated, err := backup.Stage(ctx, active, &migratedArchive)
	require.NoError(t, err)
	require.Zero(t, migrated.Behind)

	secondRecovery, err := backup.ApplyPending(ctx, &envs.Env{DBPath: active}, logger.NewDefault())
	require.NoError(t, err)
	require.Empty(t, secondRecovery)
}

func TestNewerBackupCannotBeConfirmed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	active := filepath.Join(dir, "active.db")
	newer := filepath.Join(dir, "newer.db")
	seedDatabase(t, active, "current")
	db := seedDatabase(t, newer, "future")
	_, err := db.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY);
		INSERT INTO schema_migrations VALUES ('001'), ('999')`)
	require.NoError(t, err)
	var archive bytes.Buffer
	require.NoError(t, backup.CreateZip(ctx, newer, &archive))
	preview, err := backup.Stage(ctx, active, &archive)
	require.NoError(t, err)
	require.Equal(t, 1, preview.Ahead)
	require.Equal(t, []string{"999"}, preview.Unknown)
	require.Empty(t, preview.ID)
	require.Error(t, backup.Confirm(ctx, active, preview.ID))
	require.Equal(t, "current", readMessage(t, active))
}

func TestFailedMigrationQuarantinesRestoreAndPreservesActiveDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	active := filepath.Join(dir, "active.db")
	incoming := filepath.Join(dir, "invalid.db")
	seedDatabase(t, active, "current")
	db := seedDatabase(t, incoming, "invalid")
	_, err := db.Exec("CREATE TABLE users (id TEXT PRIMARY KEY)")
	require.NoError(t, err)
	var archive bytes.Buffer
	require.NoError(t, backup.CreateZip(ctx, incoming, &archive))
	preview, err := backup.Stage(ctx, active, &archive)
	require.NoError(t, err)
	require.NoError(t, backup.Confirm(ctx, active, preview.ID))

	env := &envs.Env{DBPath: active}
	_, err = backup.ApplyPending(ctx, env, logger.NewDefault())
	require.ErrorIs(t, err, backup.ErrRestoreRejected)
	require.Equal(t, "current", readMessage(t, active))
	rejected, err := filepath.Glob(filepath.Join(backup.Directory(active), "rejected-restore-*.db"))
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	_, err = backup.ApplyPending(ctx, env, logger.NewDefault())
	require.NoError(t, err)
}

func TestStageRejectsUnexpectedSQLiteSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	incoming := filepath.Join(dir, "incoming.db")
	db := seedDatabase(t, incoming, "saved")
	_, err := db.Exec(`CREATE VIEW backup_schema_view AS SELECT content FROM agent_chat_messages`)
	require.NoError(t, err)
	var archive bytes.Buffer
	require.NoError(t, backup.CreateZip(ctx, incoming, &archive))
	_, err = backup.Stage(ctx, filepath.Join(dir, "active.db"), &archive)
	require.ErrorContains(t, err, "unsupported SQLite schema")
}

func TestIncompleteBackupPreservesActiveDatabase(t *testing.T) {
	for _, table := range []string{"agent_schedules", "agent_token_logs"} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			active := filepath.Join(dir, "active.db")
			incoming := filepath.Join(dir, "incomplete.db")
			activeDB := seedDatabase(t, active, "current")
			db := seedDatabase(t, incoming, "incomplete")
			env := &envs.Env{DBPath: active}
			log := logger.NewDefault()
			_, err := database.NewMigrationManager(db, log).RunMigrations(ctx, env)
			require.NoError(t, err)
			_, err = db.Exec("DROP TABLE " + table)
			require.NoError(t, err)
			var archive bytes.Buffer
			require.NoError(t, backup.CreateZip(ctx, incoming, &archive))
			preview, err := backup.Stage(ctx, active, &archive)
			require.NoError(t, err)
			require.NoError(t, backup.Confirm(ctx, active, preview.ID))
			require.NoError(t, activeDB.Close())

			_, err = backup.ApplyPending(ctx, env, log)
			require.ErrorIs(t, err, backup.ErrRestoreRejected)
			require.Equal(t, "current", readMessage(t, active))
		})
	}
}
