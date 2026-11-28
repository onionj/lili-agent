package cli

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onionj/lili-agent/docs"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/backup"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/server"
	"github.com/onionj/lili-agent/pkg/httpclient"
	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the server",
	Run: func(cmd *cobra.Command, args []string) {
		externalVersion := ""
		if v := rootCmd.Root().Version; v != "" {
			externalVersion = v
		}

		env := envs.NewEnv()
		if len(strings.TrimSpace(env.JWTSecret)) < 32 {
			log.Fatal("Set JWT_SECRET to a random value of at least 32 bytes (for example, openssl rand -hex 32)")
		}

		// Dynamically set Swagger info
		docs.SwaggerInfo.Version = externalVersion

		// Initialize logger
		logg := logger.NewDefault()

		// Initialize in-memory cache
		cache := database.NewCacheManager()
		defer cache.Close()

		if env.DBPath == ":memory:" || strings.HasPrefix(env.DBPath, "file:") {
			log.Fatal("DB_PATH for serve must be a filesystem path so database backup and locking use the same file")
		}
		for _, dir := range []string{filepath.Dir(env.DBPath), env.WorkspaceDir} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				log.Fatalf("Failed to prepare data directory: %v", err)
			}
		}
		if resolved, err := filepath.EvalSymlinks(env.DBPath); err == nil {
			env.DBPath = resolved
		} else if errors.Is(err, os.ErrNotExist) {
			if dir, err := filepath.EvalSymlinks(filepath.Dir(env.DBPath)); err == nil {
				env.DBPath = filepath.Join(dir, filepath.Base(env.DBPath))
			}
		}
		releaseLock, err := backup.LockInstallation(context.Background(), env.DBPath)
		if err != nil {
			log.Fatalf("Failed to lock installation: %v", err)
		}
		defer releaseLock()
		recovery, err := backup.ApplyPending(context.Background(), env, logg)
		if errors.Is(err, backup.ErrRestoreRejected) {
			logg.Warn("Using the current database after rejecting a queued restore", map[string]any{"error": err.Error()})
		} else if err != nil {
			log.Fatalf("Failed to apply queued restore (recovery database %q): %v", recovery, err)
		}
		if recovery != "" {
			logg.Info("Database restored", map[string]any{"previous_database": recovery})
		}

		// Connect to SQLite
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		db, err := database.New(ctx, env.DBPath)
		if err != nil {
			log.Fatalf("Failed to connect to SQLite: %v", err)
		}
		defer db.Close(context.Background())

		// Run automatic migrations
		migrationManager := database.NewMigrationManager(db.SQL, logg)
		if _, err := migrationManager.RunMigrations(ctx, env); err != nil {
			log.Fatalf("Failed to run migrations: %v", err)
		}

		httpClient, err := httpclient.NewClient(&http.Client{}, logg)
		if err != nil {
			log.Fatalf("Failed to create HTTP client: %v", err)
		}

		newServer, err := server.New(env, db, cache, logg, httpClient, false)
		if err != nil {
			log.Fatalf("Failed to create server: %v", err)
		}

		// Start the server
		if err := newServer.Start(); err != nil && err != http.ErrServerClosed {
			logg.Fatal("Server stopped with error", map[string]any{
				"error": err.Error(),
			})
		} else {
			logg.Info("Server stopped gracefully", nil)
		}
	},
}
