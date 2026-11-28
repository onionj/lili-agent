package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// DB holds the SQLite database connection and all data managers.
type DB struct {
	SQL   *sql.DB
	Users *UserManager
	Roles *RoleManager
}

type sqliteConnector struct{ driver.Connector }

func (c sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	// These settings belong to each physical connection, including connections
	// opened after startup when concurrent readers and writers grow the pool.
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = NORMAL",
	} {
		if _, err := conn.(driver.ExecerContext).ExecContext(ctx, pragma, nil); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("failed to execute %q: %w", pragma, err)
		}
	}
	return conn, nil
}

// New connects to SQLite, sets connection pool, applies WAL mode and initializes managers.
func New(ctx context.Context, dbPath string) (*DB, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
			return nil, fmt.Errorf("failed to prepare database directory: %w", err)
		}
	}
	connector, err := sqlite.NewConnector(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open sqlite database at %s: %w", dbPath, err)
	}
	sqlDB := sql.OpenDB(sqliteConnector{connector})

	maxConns := runtime.NumCPU()
	if maxConns < 2 {
		maxConns = 2
	}
	sqlDB.SetMaxOpenConns(maxConns)
	sqlDB.SetMaxIdleConns(maxConns)
	sqlDB.SetConnMaxLifetime(time.Hour)

	if _, err := sqlDB.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("failed to enable SQLite WAL mode: %w", err)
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
