package embedding

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVectorSchemaAdoptsExistingRowsAndRejectsFutureVersion(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "vectors.sqlite"))
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TABLE fact_vectors(id TEXT PRIMARY KEY, digest BLOB NOT NULL, vec BLOB NOT NULL); INSERT INTO fact_vectors VALUES('a',x'12',x'34')")
	require.NoError(t, err)
	for range 2 {
		store, err := openSQLite(t.Context(), dir)
		require.NoError(t, err)
		known, err := store.Digests(t.Context(), Facts, "a")
		require.NoError(t, err)
		require.Equal(t, string([]byte{0x12}), known[Key{ID: "a"}])
		require.NoError(t, store.Close())
		var version int
		require.NoError(t, db.QueryRow("PRAGMA user_version").Scan(&version))
		require.Positive(t, version)
	}
	_, err = db.Exec("PRAGMA user_version=9999")
	require.NoError(t, err)
	_, err = openSQLite(t.Context(), dir)
	require.ErrorContains(t, err, "9999")
	var version, count int
	require.NoError(t, db.QueryRow("PRAGMA user_version").Scan(&version))
	require.Equal(t, 9999, version)
	require.NoError(t, db.QueryRow("SELECT count(*) FROM document_vectors").Scan(&count))
	require.Equal(t, 1, count)
}
