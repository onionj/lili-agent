package migrations

import (
	"context"
	"database/sql"

	"github.com/onionj/lili-agent/envs"
)

// Migration defines the interface for all SQLite migrations
type Migration interface {
	GetVersion() string
	GetDescription() string
	Up(ctx context.Context, db *sql.DB, env *envs.Env) error
	Down(ctx context.Context, db *sql.DB, env *envs.Env) error
}

// BaseMigration provides common functionality
type BaseMigration struct {
	Version     string
	Description string
}

func (m *BaseMigration) GetVersion() string {
	return m.Version
}

func (m *BaseMigration) GetDescription() string {
	return m.Description
}

// Registry holds all registered migrations
var registry []Migration

// Register adds a migration to the registry
func Register(m Migration) {
	registry = append(registry, m)
}

// GetAll returns all registered migrations sorted by version
func GetAll() []Migration {
	return registry
}
