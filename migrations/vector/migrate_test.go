package vector

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestUpgradeRollsBackAndCanBeRetried(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	require.NoError(t, apply(ctx, db, []string{initialSchema}))
	_, err = db.Exec("INSERT INTO fact_vectors VALUES('a',x'12',x'34')")
	require.NoError(t, err)
	const upgrade = "ALTER TABLE fact_vectors ADD COLUMN source TEXT DEFAULT 'fact';"
	require.ErrorContains(t, apply(ctx, db, []string{initialSchema, upgrade + "INSERT INTO missing VALUES(1)"}), "migration 2")
	var version int
	require.NoError(t, db.QueryRow("PRAGMA user_version").Scan(&version))
	require.Equal(t, 1, version)
	for range 2 {
		require.NoError(t, apply(ctx, db, []string{initialSchema, upgrade}))
	}
	var source string
	require.NoError(t, db.QueryRow("SELECT source FROM fact_vectors WHERE id='a'").Scan(&source))
	require.Equal(t, "fact", source)
}
