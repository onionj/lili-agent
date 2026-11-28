package cli

import (
	"context"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/spf13/cobra"
)

var migrateCmd = &cobra.Command{
	Use:   "migrate",
	Short: "manage database migrations",
	Long:  "Manage database migrations (up, down, status)",
}

var migrateUpCmd = &cobra.Command{
	Use:   "up",
	Short: "run all pending migrations",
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
	Short: "show migration status",
	Run: func(cmd *cobra.Command, args []string) {
		env := envs.NewEnv()
		logg := logger.NewDefault()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		db, err := database.New(ctx, env.DBPath)
		if err != nil {
			logg.Fatal("Failed to connect to SQLite", map[string]any{
				"error": err.Error(),
			})
		}
		defer db.Close(context.Background())

		migrationManager := database.NewMigrationManager(db.SQL, logg)
		status, err := migrationManager.Status(ctx)
		if err != nil {
			logg.Fatal("Failed to get migration status", map[string]any{
				"error": err.Error(),
			})
		}

		logg.Info("Migration status", status)
	},
}

func init() {
	migrateCmd.AddCommand(migrateUpCmd)
	migrateCmd.AddCommand(migrateDownCmd)
	migrateCmd.AddCommand(migrateStatusCmd)
}
