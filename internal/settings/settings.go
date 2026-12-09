package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/memoryindex"
)

const DefaultPinnedMemoryChars = 4000

var ErrPinnedMemoryInUse = errors.New("pinned memory exceeds the proposed limit")

var ErrVectorBackend = errors.New("unsupported vector backend")

var ErrEmbeddingURL = errors.New("invalid embedding base URL")

var ErrEmbeddingModel = errors.New("embedding_model is required to enable semantic search")

// Settings represents all tunable non-mandatory parameters
type Settings struct {
	VectorBackend    string `json:"vector_backend"`
	EmbeddingSkills  bool   `json:"embedding_skills"`
	EmbeddingHistory bool   `json:"embedding_history"`
	EmbeddingEnabled bool   `json:"embedding_enabled"`
	EmbeddingBaseURL string `json:"embedding_base_url"`
	EmbeddingAPIKey  string `json:"-"`
	EmbeddingModel   string `json:"embedding_model"`
	ScheduleTimeouts
	DefaultLanguage      string  `json:"default_language"`
	RouterBaseURL        string  `json:"router_base_url"`
	RouterAPIKey         string  `json:"router_api_key"`
	RouterModel          string  `json:"router_model"`
	STTEnabled           bool    `json:"stt_enabled"`
	STTBaseURL           string  `json:"stt_base_url"`
	STTAPIKey            string  `json:"-"`
	STTModel             string  `json:"stt_model"`
	ContextWindow        int     `json:"context_window"`
	CompactRatio         float64 `json:"compact_ratio"`
	MaxHistoryTurns      int     `json:"max_history_turns"`
	AutoCompressTokens   int     `json:"auto_compress_tokens"`
	MaxToolIterations    int     `json:"max_tool_iterations"`
	PinnedMemoryChars    int     `json:"pinned_memory_chars"`
	CodeTimeoutSeconds   int     `json:"code_timeout_seconds"`
	TelegramAllowedUsers string  `json:"telegram_allowed_users"`
	SafetyGuardEnabled   bool    `json:"safety_guard_enabled"`
}

// ApplyEmbeddingDefaults seeds a first install. Persisted operator choices take precedence.
func (s *Settings) ApplyEmbeddingDefaults(env *envs.Env) {
	s.EmbeddingSkills, s.EmbeddingHistory = true, true
	if env == nil {
		return
	}
	s.EmbeddingBaseURL = strings.TrimRight(strings.TrimSpace(env.EmbeddingBaseURL), "/")
	s.EmbeddingAPIKey = env.EmbeddingAPIKey
	s.EmbeddingModel = strings.TrimSpace(env.EmbeddingModel)
	s.EmbeddingEnabled = env.EmbeddingEnabled
	if env.EmbeddingSkills != nil {
		s.EmbeddingSkills = *env.EmbeddingSkills
	}
	if env.EmbeddingHistory != nil {
		s.EmbeddingHistory = *env.EmbeddingHistory
	}
}

// EmbeddingConnection keeps each API key with its own endpoint.
func (s Settings) EmbeddingConnection() (string, string) {
	if s.EmbeddingBaseURL != "" {
		return s.EmbeddingBaseURL, s.EmbeddingAPIKey
	}
	return s.RouterBaseURL, s.RouterAPIKey
}

// EmbeddingOrigin is safe to show in settings and tool results.
func (s Settings) EmbeddingOrigin() string {
	base, _ := s.EmbeddingConnection()
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Store provides persistence and caching for settings
type Store struct {
	db        *sql.DB
	env       *envs.Env
	updateMu  sync.Mutex
	mu        sync.RWMutex
	cached    Settings
	listeners []func(s Settings)
}

// NewStore initializes the settings store and ensures table exists
func NewStore(db *sql.DB, env *envs.Env) (*Store, error) {
	s := &Store{
		db:  db,
		env: env,
	}

	createTable := `
	CREATE TABLE IF NOT EXISTS agent_settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at DATETIME NOT NULL
	);`
	if _, err := db.Exec(createTable); err != nil {
		return nil, fmt.Errorf("failed to ensure agent_settings table: %w", err)
	}

	if env != nil {
		if err := s.applyInstallerEdits(context.Background(), env); err != nil {
			return nil, fmt.Errorf("apply installer settings: %w", err)
		}
	}
	if err := s.reload(context.Background()); err != nil {
		return nil, err
	}

	return s, nil
}

// Persist explicitly edited installer values together with their revision.
// A subsequent dashboard edit stays effective until the next installer edit.
func (s *Store) applyInstallerEdits(ctx context.Context, env *envs.Env) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fields := []struct{ key, value, revision string }{
		{"router_base_url", env.RouterBaseURL, env.RouterBaseURLRevision},
		{"router_api_key", env.RouterAPIKey, env.RouterAPIKeyRevision},
		{"router_model", env.RouterModel, env.RouterModelRevision},
		{"telegram_allowed_users", env.TelegramAllowedUsers, env.TelegramAllowedUsersRevision},
	}
	for _, field := range fields {
		if field.revision == "" {
			continue
		}
		revisionKey := "installer_revision_" + field.key
		var applied bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_settings WHERE key = ? AND value = ?)`, revisionKey, field.revision).Scan(&applied)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_settings (key, value, updated_at)
			VALUES (?, ?, CURRENT_TIMESTAMP), (?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			field.key, field.value, revisionKey, field.revision)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// reload fetches settings from DB or defaults to env
func (s *Store) reload(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 1. Start with env or sensible defaults
	st := Settings{
		VectorBackend:        embedding.DefaultBackend,
		ScheduleTimeouts:     DefaultScheduleTimeouts(),
		DefaultLanguage:      "en",
		RouterBaseURL:        "https://api.9router.com/v1",
		RouterAPIKey:         "",
		RouterModel:          "anthropic/claude-3.5-sonnet",
		ContextWindow:        128000,
		CompactRatio:         0.50,
		MaxHistoryTurns:      100,
		AutoCompressTokens:   64000,
		MaxToolIterations:    s.env.ToolIterationLimit(),
		PinnedMemoryChars:    DefaultPinnedMemoryChars,
		CodeTimeoutSeconds:   120,
		TelegramAllowedUsers: "",
		SafetyGuardEnabled:   true,
	}

	st.ApplyEmbeddingDefaults(s.env)
	if s.env != nil {
		st.applyTranscriptionEnv(s.env)
		if s.env.AgentDefaultLanguage != "" {
			st.DefaultLanguage = s.env.AgentDefaultLanguage
		}
		if s.env.RouterBaseURL != "" {
			st.RouterBaseURL = s.env.RouterBaseURL
		}
		if s.env.RouterAPIKey != "" {
			st.RouterAPIKey = s.env.RouterAPIKey
		}
		if s.env.RouterModel != "" {
			st.RouterModel = s.env.RouterModel
		}
		if s.env.AgentContextWindow > 0 {
			st.ContextWindow = s.env.AgentContextWindow
		}
		if s.env.AgentCompactRatio > 0 {
			st.CompactRatio = s.env.AgentCompactRatio
		}
		if s.env.AgentMaxHistoryTurns > 0 {
			st.MaxHistoryTurns = s.env.AgentMaxHistoryTurns
		}
		if s.env.AgentAutoCompressTokens > 0 {
			st.AutoCompressTokens = s.env.AgentAutoCompressTokens
		}
		if s.env.AgentCodeTimeoutSeconds > 0 {
			st.CodeTimeoutSeconds = s.env.AgentCodeTimeoutSeconds
		}
		if s.env.TelegramAllowedUsers != "" {
			st.TelegramAllowedUsers = s.env.TelegramAllowedUsers
		}
	}

	// 2. Overlay from DB
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM agent_settings`)
	if err != nil {
		return fmt.Errorf("read runtime settings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		switch k {
		case "schedule_idle_seconds", "schedule_model_seconds", "schedule_script_seconds":
			_ = st.ScheduleTimeouts.Set(k, v)
		case "default_language":
			if v != "" {
				st.DefaultLanguage = v
			}
		case "router_base_url":
			if v != "" {
				st.RouterBaseURL = v
			}
		case "router_api_key":
			st.RouterAPIKey = v
		case "router_model":
			if v != "" {
				st.RouterModel = v
			}
		case "vector_backend":
			st.VectorBackend = v
		case "embedding_skills":
			st.EmbeddingSkills = v == "true"
		case "embedding_history":
			st.EmbeddingHistory = v == "true"
		case "embedding_enabled":
			st.EmbeddingEnabled = v == "true"
		case "embedding_base_url":
			st.EmbeddingBaseURL = v
		case "embedding_api_key":
			st.EmbeddingAPIKey = v
		case "embedding_model":
			st.EmbeddingModel = v
		case "stt_enabled":
			st.STTEnabled = v == "true"
		case "stt_base_url":
			st.STTBaseURL = v
		case "stt_api_key":
			st.STTAPIKey = v
		case "stt_model":
			st.STTModel = v
		case "context_window":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.ContextWindow = n
			}
		case "compact_ratio":
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				st.CompactRatio = f
			}
		case "max_history_turns":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.MaxHistoryTurns = n
			}
		case "auto_compress_tokens":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.AutoCompressTokens = n
			}
		case "max_tool_iterations":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				st.MaxToolIterations = n
			}
		case "pinned_memory_chars":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.PinnedMemoryChars = n
			}
		case "code_timeout_seconds":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				st.CodeTimeoutSeconds = n
			}
		case "telegram_allowed_users":
			st.TelegramAllowedUsers = v
		case "safety_guard_enabled":
			st.SafetyGuardEnabled = (v == "true" || v == "1")
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	s.cached = st
	return nil
}

// Get returns the cached active settings
func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cached
}

// Update saves new settings to the database and notifies listeners
func (s *Store) Update(ctx context.Context, updated Settings) error {
	return s.update(ctx, &updated, nil)
}

// ModelProviderUpdate carries only provider settings explicitly requested in a tool call.
type ModelProviderUpdate struct {
	EmbeddingBaseURL *string
	EmbeddingEnabled *bool
	EmbeddingHistory *bool
	EmbeddingSkills  *bool
	EmbeddingModel   *string
	STTBaseURL       *string
	STTModel         *string
	STTEnabled       *bool
}

// UpdateFromModel preserves operator-only settings during concurrent updates.
func (s *Store) UpdateFromModel(ctx context.Context, updated Settings) error {
	return s.update(ctx, &updated, &ModelProviderUpdate{})
}

// UpdateModelProviders applies provider changes to the latest settings without replacing other values.
func (s *Store) UpdateModelProviders(ctx context.Context, providers ModelProviderUpdate) error {
	return s.update(ctx, nil, &providers)
}

func (s *Store) update(ctx context.Context, replacement *Settings, providers *ModelProviderUpdate) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	current := s.Get()
	updated := current
	if replacement != nil {
		updated = *replacement
	}
	if providers != nil {
		updated.EmbeddingBaseURL, updated.EmbeddingAPIKey = current.EmbeddingBaseURL, current.EmbeddingAPIKey
		updated.EmbeddingEnabled, updated.EmbeddingModel = current.EmbeddingEnabled, current.EmbeddingModel
		updated.EmbeddingHistory, updated.EmbeddingSkills = current.EmbeddingHistory, current.EmbeddingSkills
		updated.VectorBackend = current.VectorBackend
		updated.TelegramAllowedUsers = current.TelegramAllowedUsers
		updated.RouterAPIKey = current.RouterAPIKey
		updated.RouterBaseURL = current.RouterBaseURL
		updated.STTEnabled = current.STTEnabled
		updated.STTBaseURL = current.STTBaseURL
		updated.STTAPIKey = current.STTAPIKey
		updated.STTModel = current.STTModel
		updated.ContextWindow = current.ContextWindow
		updated.CompactRatio = current.CompactRatio
		updated.AutoCompressTokens = current.AutoCompressTokens
		updated.SafetyGuardEnabled = current.SafetyGuardEnabled
		updated.PinnedMemoryChars = current.PinnedMemoryChars

		if providers.EmbeddingBaseURL != nil {
			baseURL := strings.TrimSpace(*providers.EmbeddingBaseURL)
			if baseURL != "" && !embedding.ValidBaseURL(baseURL) {
				return ErrEmbeddingURL
			}
			updated.EmbeddingBaseURL = strings.TrimRight(baseURL, "/")
			if updated.EmbeddingBaseURL != current.EmbeddingBaseURL {
				updated.EmbeddingAPIKey = ""
			}
		}
		if providers.EmbeddingModel != nil {
			updated.EmbeddingModel = *providers.EmbeddingModel
		}
		if providers.EmbeddingEnabled != nil {
			updated.EmbeddingEnabled = *providers.EmbeddingEnabled
		}
		if providers.EmbeddingHistory != nil {
			updated.EmbeddingHistory = *providers.EmbeddingHistory
		}
		if providers.EmbeddingSkills != nil {
			updated.EmbeddingSkills = *providers.EmbeddingSkills
		}
		if providers.STTBaseURL != nil {
			baseURL := strings.TrimSpace(*providers.STTBaseURL)
			if baseURL != "" && !embedding.ValidBaseURL(baseURL) {
				return ErrTranscriptionURL
			}
			updated.STTBaseURL = strings.TrimRight(baseURL, "/")
			if updated.STTBaseURL == "" || updated.STTBaseURL != strings.TrimRight(strings.TrimSpace(current.STTBaseURL), "/") {
				updated.STTAPIKey = ""
			}
		}
		if providers.STTModel != nil {
			updated.STTModel = strings.TrimSpace(*providers.STTModel)
		}
		if providers.STTEnabled != nil {
			updated.STTEnabled = *providers.STTEnabled
		}
		if providers.STTBaseURL != nil || providers.STTModel != nil || providers.STTEnabled != nil {
			if err := updated.ValidateTranscription(); err != nil {
				return err
			}
		}
	}
	if updated.VectorBackend == "" {
		updated.VectorBackend = embedding.DefaultBackend
	}
	if _, ok := embedding.LookupBackend(updated.VectorBackend); !ok {
		return ErrVectorBackend
	}
	if updated.EmbeddingBaseURL != "" && !embedding.ValidBaseURL(updated.EmbeddingBaseURL) {
		return ErrEmbeddingURL
	}
	if updated.EmbeddingBaseURL == "" {
		updated.EmbeddingAPIKey = ""
	}
	updated.EmbeddingModel = strings.TrimSpace(updated.EmbeddingModel)
	if updated.EmbeddingEnabled && updated.EmbeddingModel == "" {
		return ErrEmbeddingModel
	}
	if updated.PinnedMemoryChars <= 0 {
		return fmt.Errorf("pinned memory limit must be positive")
	}
	if updated.MaxToolIterations < 0 {
		return fmt.Errorf("tool iteration limit must be nonnegative")
	}

	if err := updated.ScheduleTimeouts.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	pairs := map[string]string{
		"schedule_idle_seconds":   strconv.Itoa(updated.ScheduleIdleSeconds),
		"schedule_model_seconds":  strconv.Itoa(updated.ScheduleModelSeconds),
		"schedule_script_seconds": strconv.Itoa(updated.ScheduleScriptSeconds),
		"default_language":        updated.DefaultLanguage,
		"router_base_url":         updated.RouterBaseURL,
		"router_api_key":          updated.RouterAPIKey,
		"router_model":            updated.RouterModel,
		"vector_backend":          updated.VectorBackend,
		"embedding_skills":        strconv.FormatBool(updated.EmbeddingSkills),
		"embedding_history":       strconv.FormatBool(updated.EmbeddingHistory),
		"embedding_enabled":       strconv.FormatBool(updated.EmbeddingEnabled),
		"embedding_api_key":       updated.EmbeddingAPIKey,
		"embedding_base_url":      updated.EmbeddingBaseURL,
		"embedding_model":         updated.EmbeddingModel,
		"stt_enabled":             strconv.FormatBool(updated.STTEnabled),
		"stt_base_url":            updated.STTBaseURL,
		"stt_api_key":             updated.STTAPIKey,
		"stt_model":               updated.STTModel,
		"context_window":          strconv.Itoa(updated.ContextWindow),
		"compact_ratio":           fmt.Sprintf("%.2f", updated.CompactRatio),
		"max_history_turns":       strconv.Itoa(updated.MaxHistoryTurns),
		"auto_compress_tokens":    strconv.Itoa(updated.AutoCompressTokens),
		"max_tool_iterations":     strconv.Itoa(updated.MaxToolIterations),
		"pinned_memory_chars":     strconv.Itoa(updated.PinnedMemoryChars),
		"code_timeout_seconds":    strconv.Itoa(updated.CodeTimeoutSeconds),
		"telegram_allowed_users":  updated.TelegramAllowedUsers,
		"safety_guard_enabled":    strconv.FormatBool(updated.SafetyGuardEnabled),
	}

	query := `INSERT INTO agent_settings (key, value, updated_at) VALUES (?, ?, ?)
	          ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`

	for k, v := range pairs {
		if _, err := tx.ExecContext(ctx, query, k, v, now); err != nil {
			return fmt.Errorf("failed to update setting %s: %w", k, err)
		}
	}

	if updated.PinnedMemoryChars < current.PinnedMemoryChars {
		usage, err := memoryindex.PinnedChars(ctx, tx)
		if err != nil {
			return err
		}
		if usage > updated.PinnedMemoryChars {
			return ErrPinnedMemoryInUse
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	s.cached = updated
	listeners := make([]func(s Settings), len(s.listeners))
	copy(listeners, s.listeners)
	s.mu.Unlock()

	for _, fn := range listeners {
		fn(updated)
	}

	return nil
}

// OnChange registers a callback triggered whenever settings change
func (s *Store) OnChange(fn func(s Settings)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}
