package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/spf13/cobra"
)

var migrateCmd = &cobra.Command{
	Use:   "migrate",
	Short: "manage database migrations",
	Long:  "Manage database migrations (up, down, status)",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
}

var migrateUpCmd = &cobra.Command{
	Use:   "up",
	Args:  cobra.NoArgs,
	Short: "run pending main database migrations",
	Run: func(cmd *cobra.Command, args []string) {
		env := envs.NewEnv()
		logg := logger.NewDefault()

		ctx := cmd.Context()

		db, err := database.New(ctx, env.DBPath)
		if err != nil {
			logg.Fatal("Failed to connect to SQLite", map[string]any{
				"error": err.Error(),
			})
		}
		defer db.Close(context.Background())

		migrationManager := database.NewMigrationManager(db.SQL, logg)
		applied, err := migrationManager.RunMigrations(ctx, env)
		if err != nil {
			logg.Fatal("Failed to run migrations", map[string]any{
				"error":   err.Error(),
				"applied": applied,
			})
		}

		logg.Info("All migrations completed successfully", map[string]any{
			"applied": applied,
			"count":   len(applied),
		})
	},
}

var migrateDownCmd = &cobra.Command{
	Use:   "down",
	Args:  cobra.NoArgs,
	Short: "rollback the last applied migration",
	Run: func(cmd *cobra.Command, args []string) {
		env := envs.NewEnv()
		logg := logger.NewDefault()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		db, err := database.New(ctx, env.DBPath)
		if err != nil {
			logg.Fatal("Failed to connect to SQLite", map[string]any{
				"error": err.Error(),
			})
		}
		defer db.Close(context.Background())

		migrationManager := database.NewMigrationManager(db.SQL, logg)
		rolledBack, err := migrationManager.Rollback(ctx, env)
		if err != nil {
			logg.Fatal("Failed to rollback migration", map[string]any{
				"error":   err.Error(),
				"version": rolledBack,
			})
		}

		logg.Info("Migration rollback completed", map[string]any{
			"version": rolledBack,
		})
	},
}

var migrateStatusCmd = &cobra.Command{
	Use:   "status",
	Args:  cobra.NoArgs,
	Short: "show main database migrations and the local vector schema",
	RunE: func(cmd *cobra.Command, args []string) error {
		env := envs.NewEnv()
		logg := logger.NewDefault()

		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()

		db, err := database.New(ctx, env.DBPath)
		if err != nil {
			return fmt.Errorf("open main database: %w", err)
		}
		defer db.Close(context.Background())

		migrationManager := database.NewMigrationManager(db.SQL, logg)
		status, err := migrationManager.Status(ctx)
		if err != nil {
			return fmt.Errorf("inspect main schema: %w", err)
		}

		logg.Info("Main database migration status", status)
		id := embedding.DefaultBackend
		var hasSettings bool
		if err := db.SQL.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='agent_settings' AND type='table')").Scan(&hasSettings); err != nil {
			return err
		}
		if hasSettings {
			if err := db.SQL.QueryRowContext(ctx, "SELECT value FROM agent_settings WHERE key='vector_backend'").Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		backend, ok := embedding.LookupBackend(id)
		if !ok {
			return fmt.Errorf("unknown vector backend %q", id)
		}
		vectors, err := backend.Inspect(ctx, env.DataDir)
		if err != nil {
			return fmt.Errorf("read vector schema: %w", err)
		}
		if !vectors.Exists {
			cmd.Println("Vector index: not created")
		} else {
			cmd.Printf("%s vector schema: %d (supported %d)\n", backend.Name(), vectors.Version, vectors.Supported)
		}
		return nil
	},
}

func init() {
	migrateCmd.AddCommand(migrateUpCmd)
	migrateCmd.AddCommand(migrateDownCmd)
	migrateCmd.AddCommand(migrateStatusCmd)
}
