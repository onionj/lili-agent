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
	require.Equal(t, []string{"001"}, applied)

	admin, err := db.Roles.GetByName(ctx, "admin")
	require.NoError(t, err)
	assert.ElementsMatch(t, types.AllPermissions, admin.Permissions)

	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Empty(t, applied)

	rolledBack, err := manager.Rollback(ctx, env)
	require.NoError(t, err)
	require.Equal(t, "001", rolledBack)
	var remaining int
	require.NoError(t, db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema
		WHERE type = 'table' AND name <> 'schema_migrations'`).Scan(&remaining))
	require.Zero(t, remaining)

	applied, err = manager.RunMigrations(ctx, env)
	require.NoError(t, err)
	require.Equal(t, []string{"001"}, applied)
}
