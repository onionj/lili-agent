package embedding

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/onionj/lili-agent/migrations/vector"
	_ "modernc.org/sqlite"
)

type sqliteBackend struct{}

func (sqliteBackend) ID() string                { return DefaultBackend }
func (sqliteBackend) Name() string              { return "SQLite" }
func (sqliteBackend) Open(dir string) OpenStore { return SQLite(dir) }
func (sqliteBackend) Inspect(ctx context.Context, dir string) (SchemaStatus, error) {
	return SQLiteStatus(ctx, dir)
}

type sqliteStore struct{ db *sql.DB }

var _ VectorStore = (*sqliteStore)(nil)

func SQLite(dir string) OpenStore {
	return func(ctx context.Context) (VectorStore, error) { return openSQLite(ctx, dir) }
}

func (s *sqliteStore) Close() error { return s.db.Close() }

type SchemaStatus struct {
	Exists    bool
	Version   int
	Supported int
}

func sqliteURI(path, mode string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	uri := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(absolute), "/"), RawQuery: "mode=" + mode}
	return uri.String(), nil
}

// SQLiteStatus inspects the optional index without creating it or applying migrations.
func SQLiteStatus(ctx context.Context, dir string) (SchemaStatus, error) {
	status := SchemaStatus{Supported: vector.LatestVersion()}
	db, err := existingSQLite(dir)
	if db == nil || err != nil {
		return status, err
	}
	defer db.Close()
	status.Exists = true
	err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&status.Version)
	return status, err
}

func existingSQLite(dir string) (*sql.DB, error) {
	path := filepath.Join(dir, "vectors.sqlite")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	uri, err := sqliteURI(path, "ro")
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", uri)
}

func (sqliteBackend) Stats(ctx context.Context, dir string, fingerprint []byte) (StoreStats, error) {
	var stats StoreStats
	db, err := existingSQLite(dir)
	if db == nil || err != nil {
		return stats, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT collection, COUNT(*) FROM document_vectors WHERE EXISTS (SELECT 1 FROM index_identity WHERE fingerprint=?) GROUP BY collection", fingerprint)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	stats.Exists = true
	stats.Vectors = make(map[Collection]int64)
	for rows.Next() {
		var kind Collection
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			return stats, err
		}
		stats.Vectors[kind] = count
	}
	return stats, rows.Err()
}

func openSQLite(ctx context.Context, dir string) (*sqliteStore, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "vectors.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	uri, err := sqliteURI(path, "rw")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := vector.Migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &sqliteStore{db}, nil
}

func (s *sqliteStore) SelectModel(ctx context.Context, fingerprint []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO index_identity(singleton,fingerprint) VALUES(1,?)
 ON CONFLICT(singleton) DO UPDATE SET fingerprint=excluded.fingerprint WHERE fingerprint<>excluded.fingerprint`, fingerprint)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 0 {
		if _, err = tx.ExecContext(ctx, "DELETE FROM document_vectors"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *sqliteStore) Digests(ctx context.Context, collection Collection, id string) (map[Key]string, error) {
	known := map[Key]string{}
	query := "SELECT id,part,digest FROM document_vectors WHERE collection=?"
	args := []any{collection}
	if id != "" {
		query += " AND id=?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k Key
		var digest string
		if err = rows.Scan(&k.ID, &k.Part, &digest); err != nil {
			rows.Close()
			return nil, err
		}
		known[k] = digest
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return known, nil
}
func (s *sqliteStore) Delete(ctx context.Context, collection Collection, k Key) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM document_vectors WHERE collection=? AND id=? AND part=?", collection, k.ID, k.Part)
	return err
}
func (s *sqliteStore) Upsert(ctx context.Context, collection Collection, records []Record) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, rec := range records {

		_, err = tx.ExecContext(ctx, "INSERT INTO document_vectors(collection,id,part,session,digest,vec) VALUES(?,?,?,?,?,?) ON CONFLICT(collection,id,part) DO UPDATE SET session=excluded.session,digest=excluded.digest,vec=excluded.vec", collection, rec.ID, rec.Part, rec.Session, rec.Digest, encodeVector(rec.Vector))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *sqliteStore) Nearest(ctx context.Context, filter Filter, v []float32, limit int) ([]Hit, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := "SELECT id,part,digest,vec FROM document_vectors WHERE collection=? AND id<>?"
	args := []any{filter.Collection, filter.ExcludeID}
	if filter.Session != "" {
		query += " AND session=?"
		args = append(args, filter.Session)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id,part", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var h Hit
		var blob []byte
		if err = rows.Scan(&h.ID, &h.Part, &h.Digest, &blob); err != nil {
			return nil, err
		}
		if len(blob) != 4*len(v) {
			return nil, fmt.Errorf("embedding dimension changed")
		}
		for j, x := range v {
			h.Score += float64(x) * float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[j*4:])))
		}
		if h.Score <= 0 || (len(hits) == limit && h.Score <= hits[limit-1].Score) {
			continue
		}
		// Keep the best chunk per message, so one long reply cannot fill a page.
		duplicate := false
		for i, prev := range hits {
			if prev.ID == h.ID {
				if h.Score <= prev.Score {
					duplicate = true
				} else {
					hits = append(hits[:i], hits[i+1:]...)
				}
				break
			}
		}
		if duplicate {
			continue
		}
		pos := sort.Search(len(hits), func(n int) bool { return hits[n].Score < h.Score })
		hits = append(hits, Hit{})
		copy(hits[pos+1:], hits[pos:])
		hits[pos] = h
		if len(hits) > limit {
			hits = hits[:limit]
		}
	}
	return hits, rows.Err()
}

func (sqliteBackend) ReadDigests(ctx context.Context, dir string, kind Collection) (map[Key]string, error) {
	db, err := existingSQLite(dir)
	if db == nil || err != nil {
		return nil, err
	}
	defer db.Close()
	return (&sqliteStore{db: db}).Digests(ctx, kind, "")
}
