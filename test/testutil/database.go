package testutil

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/pkg/logger"
	pwhash "github.com/onionj/lili-agent/pkg/password"
)

var testDBCounter int64

// SetupTestDB creates and connects to an isolated test SQLite database.
func SetupTestDB() (*database.DB, error) {
	n := atomic.AddInt64(&testDBCounter, 1)
	dbPath := fmt.Sprintf("file:test_%d_%s?mode=memory&cache=shared", n, uuid.New().String()[:8])
	db, err := database.New(context.Background(), dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to test database: %w", err)
	}

	return db, nil
}

// SetupTestCache initializes a test cache
func SetupTestCache() *database.CacheManager {
	return database.NewCacheManager()
}

// ResetDBAndRunMigrations drops existing tables and applies all migrations
func ResetDBAndRunMigrations(db *database.DB) error {
	_, _ = db.SQL.Exec("DROP TABLE IF EXISTS users;")
	_, _ = db.SQL.Exec("DROP TABLE IF EXISTS roles;")
	_, _ = db.SQL.Exec("DROP TABLE IF EXISTS schema_migrations;")

	env := envs.NewEnv()
	migrationManager := database.NewMigrationManager(db.SQL, NewTestLogger())
	_, err := migrationManager.RunMigrations(context.Background(), env)
	return err
}

// CreateTestUser creates or updates a user in the test database.
func CreateTestUser(db *database.DB, username, password string, roles []string) (*models.User, error) {
	hashedPassword, err := pwhash.Hash(password)
	if err != nil {
		return nil, err
	}

	user, err := db.Users.GetByUsername(context.Background(), username)
	if err == nil && user != nil {
		user.PasswordHash = hashedPassword
		user.Roles = roles
		user.IsActive = true
		_ = db.Users.Update(context.Background(), user)
		return user, nil
	}

	user = &models.User{
		ID:           uuid.New().String(),
		Username:     username,
		DisplayName:  username,
		PasswordHash: hashedPassword,
		Roles:        roles,
		IsActive:     true,
	}

	if err := db.Users.Create(context.Background(), user); err != nil {
		return nil, err
	}

	return user, nil
}

// NewTestLogger creates a logger for testing
func NewTestLogger() *logger.Logger {
	return logger.NewDefault()
}
