package database

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLitePragmasApplyOnEachConnection(t *testing.T) {
	ctx := context.Background()
	db, err := New(ctx, filepath.Join(t.TempDir(), "lili.db"))
	require.NoError(t, err)
	defer db.Close(ctx)

	first, err := db.SQL.Conn(ctx)
	require.NoError(t, err)
	defer first.Close()
	second, err := db.SQL.Conn(ctx)
	require.NoError(t, err)
	defer second.Close()

	var timeout, foreignKeys, synchronous int
	require.NoError(t, second.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout))
	require.NoError(t, second.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys))
	require.NoError(t, second.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous))
	require.Equal(t, 5000, timeout)
	require.Equal(t, 1, foreignKeys)
	require.Equal(t, 1, synchronous)
}
