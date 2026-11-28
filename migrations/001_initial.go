package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/memoryindex"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/password"
)

type Migration001 struct {
	BaseMigration
}

func init() {
	Register(&Migration001{
		BaseMigration: BaseMigration{
			Version:     "001",
			Description: "Create initial database schema and seed default settings",
		},
	})
}

func (m *Migration001) Up(ctx context.Context, db *sql.DB, env *envs.Env) error {
	schema := `
	-- Roles
	CREATE TABLE IF NOT EXISTS roles (
		id TEXT PRIMARY KEY,
		name TEXT UNIQUE NOT NULL,
		permissions TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	);

	-- Users
	CREATE TABLE IF NOT EXISTS users (
		id TEXT PRIMARY KEY,
		username TEXT UNIQUE NOT NULL,
		display_name TEXT DEFAULT '',
		password_hash TEXT NOT NULL,
		roles TEXT NOT NULL,
		is_active INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		deleted_at DATETIME DEFAULT NULL,
		deleted_reason TEXT DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_users_username ON users(username);
	CREATE INDEX IF NOT EXISTS idx_users_deleted_at ON users(deleted_at);

	-- Agent Schedules & Reminders
	CREATE TABLE IF NOT EXISTS agent_schedules (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		chat_id INTEGER NOT NULL DEFAULT 0,
		thread_id INTEGER NOT NULL DEFAULT 0,
		task_prompt TEXT NOT NULL,
		cron_expr TEXT DEFAULT '',
		run_at DATETIME DEFAULT NULL,
		is_recurring INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'active',
		last_run_at DATETIME DEFAULT NULL,
		next_run_at DATETIME DEFAULT NULL,
		last_result TEXT DEFAULT '',
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		mode TEXT NOT NULL DEFAULT 'task',
		context_mode TEXT NOT NULL DEFAULT 'isolated'
	);
	CREATE INDEX IF NOT EXISTS idx_schedules_next_run ON agent_schedules(status, next_run_at);

	-- Agent Token Logs & Leak Detection
	CREATE TABLE IF NOT EXISTS agent_token_logs (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		model TEXT NOT NULL,
		prompt_tokens INTEGER NOT NULL DEFAULT 0,
		completion_tokens INTEGER NOT NULL DEFAULT 0,
		cached_tokens INTEGER NOT NULL DEFAULT 0,
		total_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		tool_iterations INTEGER NOT NULL DEFAULT 0,
		user_query TEXT DEFAULT '',
		created_at DATETIME NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_token_logs_session ON agent_token_logs(session_id);
	CREATE INDEX IF NOT EXISTS idx_token_logs_created ON agent_token_logs(created_at DESC);

	CREATE TABLE IF NOT EXISTS agent_message_prefixes (
		message_id TEXT PRIMARY KEY REFERENCES agent_chat_messages(id) ON DELETE CASCADE,
		prefix TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS agent_message_attachments (
		message_id TEXT PRIMARY KEY REFERENCES agent_chat_messages(id) ON DELETE CASCADE,
		files TEXT NOT NULL
	);

	-- Agent Dynamic Configuration & Runtime Settings
	CREATE TABLE IF NOT EXISTS agent_settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at DATETIME NOT NULL
	);
	`

	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("failed to create initial database schema: %w", err)
	}

	if err := memoryindex.Ensure(ctx, db); err != nil {
		return fmt.Errorf("failed to create memory index: %w", err)
	}

	now := time.Now().UTC()

	// Insert admin role
	adminPermsJSON, err := json.Marshal(types.AllPermissions)
	if err != nil {
		return fmt.Errorf("failed to marshal admin permissions: %w", err)
	}

	adminRoleID := uuid.New().String()
	insertRoleQuery := `
	INSERT OR IGNORE INTO roles (id, name, permissions, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?);`
	if _, err := db.ExecContext(ctx, insertRoleQuery, adminRoleID, "admin", string(adminPermsJSON), now, now); err != nil {
		return fmt.Errorf("failed to insert admin role: %w", err)
	}

	// Create initial admin user if env variables provided
	if env != nil && env.InitialAdminUser != "" && env.InitialAdminPass != "" {
		hash, err := password.HashPassword(env.InitialAdminPass)
		if err != nil {
			return fmt.Errorf("failed to hash initial admin password: %w", err)
		}

		adminRolesJSON, err := json.Marshal([]string{"admin"})
		if err != nil {
			return fmt.Errorf("failed to marshal initial admin roles: %w", err)
		}

		adminUserID := uuid.New().String()
		insertUserQuery := `
		INSERT OR IGNORE INTO users (id, username, display_name, password_hash, roles, is_active, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?);`
		if _, err := db.ExecContext(ctx, insertUserQuery, adminUserID, env.InitialAdminUser, "Administrator", hash, string(adminRolesJSON), now, now); err != nil {
			return fmt.Errorf("failed to insert initial admin user: %w", err)
		}
	}

	// Seed non-mandatory runtime settings (can be tuned via Web Panel)
	defaultSettings := map[string]string{
		"default_language":       "en",
		"router_model":           "anthropic/claude-3.5-sonnet",
		"context_window":         "128000",
		"compact_ratio":          "0.50",
		"max_history_turns":      "100",
		"auto_compress_tokens":   "64000",
		"max_tool_iterations":    "30",
		"code_timeout_seconds":   "120",
		"telegram_allowed_users": "",
		"safety_guard_enabled":   "true",
	}

	if env != nil {
		if env.AgentDefaultLanguage != "" {
			defaultSettings["default_language"] = env.AgentDefaultLanguage
		}
		if env.RouterModel != "" {
			defaultSettings["router_model"] = env.RouterModel
		}
		if env.AgentContextWindow > 0 {
			defaultSettings["context_window"] = fmt.Sprintf("%d", env.AgentContextWindow)
		}
		if env.AgentCompactRatio > 0 {
			defaultSettings["compact_ratio"] = fmt.Sprintf("%.2f", env.AgentCompactRatio)
		}
		if env.AgentMaxHistoryTurns > 0 {
			defaultSettings["max_history_turns"] = fmt.Sprintf("%d", env.AgentMaxHistoryTurns)
		}
		if env.AgentAutoCompressTokens > 0 {
			defaultSettings["auto_compress_tokens"] = fmt.Sprintf("%d", env.AgentAutoCompressTokens)
		}
		if env.AgentMaxToolIterations > 0 {
			defaultSettings["max_tool_iterations"] = fmt.Sprintf("%d", env.AgentMaxToolIterations)
		}
		if env.AgentCodeTimeoutSeconds > 0 {
			defaultSettings["code_timeout_seconds"] = fmt.Sprintf("%d", env.AgentCodeTimeoutSeconds)
		}
		if env.TelegramAllowedUsers != "" {
			defaultSettings["telegram_allowed_users"] = env.TelegramAllowedUsers
		}
	}

	for k, v := range defaultSettings {
		if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO agent_settings (key, value, updated_at) VALUES (?, ?, ?)`, k, v, now); err != nil {
			return fmt.Errorf("failed to seed setting %s: %w", k, err)
		}
	}

	return nil
}

func (m *Migration001) Down(ctx context.Context, db *sql.DB, env *envs.Env) error {
	dropQuery := `
	DROP TABLE IF EXISTS agent_session_memory_snapshots;
	DROP TABLE IF EXISTS agent_memory_terms;
	DROP TABLE IF EXISTS agent_memories;
	DROP TABLE IF EXISTS agent_message_prefixes;
	DROP TABLE IF EXISTS agent_message_attachments;
	DROP TABLE IF EXISTS agent_settings;
	DROP TABLE IF EXISTS agent_token_logs;
	DROP TABLE IF EXISTS agent_schedules;
	DROP TABLE IF EXISTS users;
	DROP TABLE IF EXISTS roles;`
	_, err := db.ExecContext(ctx, dropQuery)
	return err
}
