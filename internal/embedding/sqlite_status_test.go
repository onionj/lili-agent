package embedding

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVectorStatusDoesNotCreateOrUpgradeFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with ? and #")
	require.NoError(t, os.Mkdir(dir, 0700))
	status, err := SQLiteStatus(t.Context(), dir)
	require.NoError(t, err)
	require.False(t, status.Exists)
	path := filepath.Join(dir, "vectors.sqlite")
	require.NoFileExists(t, path)
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("PRAGMA user_version=999")
	require.NoError(t, err)
	status, err = SQLiteStatus(t.Context(), dir)
	require.NoError(t, err)
	require.True(t, status.Exists)
	require.Equal(t, 999, status.Version)
	require.Less(t, status.Supported, status.Version)
}

func TestBackendStatsReadPersistedChunksWithoutCreatingIndex(t *testing.T) {
	backend, ok := LookupBackend(DefaultBackend)
	require.True(t, ok)
	dir := t.TempDir()
	stats, err := backend.Stats(t.Context(), dir, []byte("test"))
	require.NoError(t, err)
	require.False(t, stats.Exists)
	require.NoFileExists(t, filepath.Join(dir, "vectors.sqlite"))
	store, err := backend.Open(dir)(t.Context())
	require.NoError(t, err)
	require.NoError(t, store.SelectModel(t.Context(), []byte("test")))
	for part := range 2 {
		err = store.Upsert(t.Context(), History, []Record{{Key: Key{ID: "one-message", Part: part}, Digest: []byte{1}, Vector: []float32{1, 0}}})
		require.NoError(t, err)
	}
	require.NoError(t, store.Close())
	stats, err = backend.Stats(t.Context(), dir, []byte("test"))
	require.NoError(t, err)
	require.True(t, stats.Exists)
	require.Equal(t, int64(2), stats.Vectors[History])
}

func TestOpeningIndexForNewModelDiscardsOnlyDerivedVectors(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	a := Client{BaseURL: "http://localhost/v1", Model: "a"}
	idx, err := openIndex(ctx, SQLite(dir), a, nil)
	require.NoError(t, err)
	for _, kind := range []Collection{Facts, Skills, History} {
		require.NoError(t, idx.store.Upsert(ctx, kind, []Record{{Key: Key{ID: "x"}, Digest: a.Digest("content"), Vector: []float32{1}}}))
	}
	require.NoError(t, idx.store.Close())
	idx, err = openIndex(ctx, SQLite(dir), a, nil)
	require.NoError(t, err)
	rows, err := idx.store.Digests(ctx, Facts, "")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NoError(t, idx.store.Close())
	b := a
	b.Model = "b"
	stats, err := (sqliteBackend{}).Stats(ctx, dir, b.Digest(""))
	require.NoError(t, err)
	require.Zero(t, stats.Total())
	idx, err = openIndex(ctx, SQLite(dir), b, nil)
	require.NoError(t, err)
	defer idx.store.Close()
	for _, kind := range []Collection{Facts, Skills, History} {
		rows, err := idx.store.Digests(ctx, kind, "")
		require.NoError(t, err)
		require.Empty(t, rows)
	}
}

func TestDisabledModelChangeClearsExistingIndexWithoutCallingProvider(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	c := Client{BaseURL: "http://localhost:1/v1", Model: "first"}
	idx, err := openIndex(ctx, SQLite(dir), c, nil)
	require.NoError(t, err)
	require.NoError(t, idx.store.Upsert(ctx, History, []Record{{Key: Key{ID: "x"}, Digest: c.Digest("content"), Vector: []float32{1}}}))
	require.NoError(t, idx.store.Close())
	svc := NewService(nil, dir, nil)
	defer svc.Close()
	c.Model = "second"
	svc.Configure(false, DefaultBackend, c, Sources{})
	<-svc.done
	require.Equal(t, "off", svc.Status())
	read, err := (sqliteBackend{}).ReadDigests(ctx, dir, History)
	require.NoError(t, err)
	require.Empty(t, read)
}
