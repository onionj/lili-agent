package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/logger"
)

type MigrationManager struct {
	db     *sql.DB
	logger *logger.Logger
}

// NewMigrationManager creates a new MigrationManager for SQLite
func NewMigrationManager(db *sql.DB, log *logger.Logger) *MigrationManager {
	return &MigrationManager{
		db:     db,
		logger: log,
	}
}

func (m *MigrationManager) ensureMigrationsTable(ctx context.Context) error {
	query := `
	CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		description TEXT NOT NULL,
		applied_at DATETIME NOT NULL
	);`
	_, err := m.db.ExecContext(ctx, query)
	return err
}

func (m *MigrationManager) isMigrationApplied(ctx context.Context, version string) (bool, error) {
	var count int
	err := m.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (m *MigrationManager) recordMigration(ctx context.Context, version, description string) error {
	query := `INSERT INTO schema_migrations (version, description, applied_at) VALUES (?, ?, ?)`
	_, err := m.db.ExecContext(ctx, query, version, description, time.Now().UTC())
	return err
}

func (m *MigrationManager) removeMigration(ctx context.Context, version string) error {
	query := `DELETE FROM schema_migrations WHERE version = ?`
	_, err := m.db.ExecContext(ctx, query, version)
	return err
}

// RunMigrations applies all pending migrations
func (m *MigrationManager) RunMigrations(ctx context.Context, env *envs.Env) ([]string, error) {
	if err := m.ensureMigrationsTable(ctx); err != nil {
		return nil, fmt.Errorf("failed to ensure migrations table: %w", err)
	}

	allMigrations := migrations.GetAll()
	if len(allMigrations) == 0 {
		m.logger.Info("No migrations to run", nil)
		return nil, nil
	}

	var applied []string

	for _, migration := range allMigrations {
		alreadyApplied, err := m.isMigrationApplied(ctx, migration.GetVersion())
		if err != nil {
			return applied, err
		}

		if alreadyApplied {
			continue
		}

		m.logger.Info(fmt.Sprintf("Running migration %s: %s", migration.GetVersion(), migration.GetDescription()), nil)
		if err := migration.Up(ctx, m.db, env); err != nil {
			m.logger.Error(fmt.Sprintf("Migration %s failed: %v", migration.GetVersion(), err), nil)
			return applied, err
		}

		if err := m.recordMigration(ctx, migration.GetVersion(), migration.GetDescription()); err != nil {
			return applied, err
		}

		applied = append(applied, migration.GetVersion())
		m.logger.Info(fmt.Sprintf("Migration %s completed successfully", migration.GetVersion()), nil)
	}

	return applied, nil
}

// Rollback rolls back the last applied migration
func (m *MigrationManager) Rollback(ctx context.Context, env *envs.Env) (string, error) {
	if err := m.ensureMigrationsTable(ctx); err != nil {
		return "", err
	}

	var version, description string
	err := m.db.QueryRowContext(ctx, "SELECT version, description FROM schema_migrations ORDER BY applied_at DESC LIMIT 1").Scan(&version, &description)
	if err == sql.ErrNoRows {
		m.logger.Info("No migrations to rollback", nil)
		return "", nil
	}
	if err != nil {
		return "", err
	}

	var targetMigration migrations.Migration
	for _, mig := range migrations.GetAll() {
		if mig.GetVersion() == version {
			targetMigration = mig
			break
		}
	}

	if targetMigration == nil {
		return "", fmt.Errorf("migration %s not found in registry", version)
	}

	m.logger.Info(fmt.Sprintf("Rolling back migration %s: %s", version, description), nil)
	if err := targetMigration.Down(ctx, m.db, env); err != nil {
		return "", fmt.Errorf("failed to rollback migration %s: %w", version, err)
	}

	if err := m.removeMigration(ctx, version); err != nil {
		return "", err
	}

	m.logger.Info(fmt.Sprintf("Rollback of migration %s completed successfully", version), nil)
	return version, nil
}

// Status returns status of all registered migrations
func (m *MigrationManager) Status(ctx context.Context) (map[string]any, error) {
	if err := m.ensureMigrationsTable(ctx); err != nil {
		return nil, err
	}

	result := make(map[string]any)
	for _, mig := range migrations.GetAll() {
		applied, err := m.isMigrationApplied(ctx, mig.GetVersion())
		if err != nil {
			return nil, err
		}
		result[mig.GetVersion()] = map[string]any{
			"description": mig.GetDescription(),
			"applied":     applied,
		}
	}
	return result, nil
}
