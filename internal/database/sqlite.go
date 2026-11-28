package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// DB holds the SQLite database connection and all data managers.
type DB struct {
	SQL   *sql.DB
	Users *UserManager
	Roles *RoleManager
}

// New connects to SQLite, sets connection pool, applies WAL mode and initializes managers.
func New(ctx context.Context, dbPath string) (*DB, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
			return nil, fmt.Errorf("failed to prepare database directory: %w", err)
		}
	}
	sqlDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open sqlite database at %s: %w", dbPath, err)
	}

	maxConns := runtime.NumCPU()
	if maxConns < 2 {
		maxConns = 2
	}
	sqlDB.SetMaxOpenConns(maxConns)
	sqlDB.SetMaxIdleConns(maxConns)
	sqlDB.SetConnMaxLifetime(time.Hour)

	// Configure SQLite PRAGMAs
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, pragma := range pragmas {
		if _, err := sqlDB.ExecContext(ctx, pragma); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("failed to execute pragma %q: %w", pragma, err)
		}
	}

	return &DB{
		SQL:   sqlDB,
		Users: NewUserManager(sqlDB),
		Roles: NewRoleManager(sqlDB),
	}, nil
}

// Close gracefully closes the SQLite database.
func (d *DB) Close(ctx context.Context) error {
	if d.SQL != nil {
		return d.SQL.Close()
	}
	return nil
}
