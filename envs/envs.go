package envs

import (
	"log"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/onionj/lili-agent/pkg/nocopy"
	"github.com/spf13/viper"
)

const DefaultAgentMaxToolIterations = 1000

type Env struct {
	BrowserURL         string `mapstructure:"LILI_BROWSER_URL"`
	BrowserToken       string `mapstructure:"LILI_BROWSER_TOKEN"`
	noCopy             nocopy.NoCopy
	ServerAddress      string `mapstructure:"SERVER_ADDRESS"`
	TLSCertFile        string `mapstructure:"TLS_CERT_FILE"`
	TLSKeyFile         string `mapstructure:"TLS_KEY_FILE"`
	HostURL            string `mapstructure:"HOST_URL"`
	SubPath            string `mapstructure:"SUB_PATH"`
	InstanceName       string `mapstructure:"LILI_INSTANCE_NAME"`
	AccessMode         string `mapstructure:"LILI_ACCESS_MODE"`
	DataDir            string `mapstructure:"LILI_DATA_DIR"`
	DBPath             string `mapstructure:"DB_PATH"`
	LogLevel           string `mapstructure:"LOG_LEVEL"`
	CORSAllowedOrigins string `mapstructure:"CORS_ALLOWED_ORIGINS"`
	SwaggerUser        string `mapstructure:"SWAGGER_USER"`
	SwaggerPassword    string `mapstructure:"SWAGGER_PASSWORD"`
	InitialAdminUser   string `mapstructure:"INITIAL_ADMIN_USER"`
	InitialAdminPass   string `mapstructure:"INITIAL_ADMIN_PASS"`

	// JWT signing secret for sessions (HS256); at least 32 bytes.
	JWTSecret string `mapstructure:"JWT_SECRET"`

	// Captcha on admin login; false for local testing.
	MaxLoginSessions int  `mapstructure:"MAX_LOGIN_SESSIONS"`
	CaptchaEnabled   bool `mapstructure:"CAPTCHA_ENABLED"`

	// Hops allowed to set X-Forwarded-For, comma-separated IPs or CIDRs.
	TrustedProxies string `mapstructure:"TRUSTED_PROXIES"`

	// 9router & LLM configuration
	RouterBaseURL string `mapstructure:"ROUTER_BASE_URL"`
	RouterAPIKey  string `mapstructure:"ROUTER_API_KEY"`
	RouterModel   string `mapstructure:"ROUTER_MODEL"`

	// The installer stamps individual edited fields so the service can reconcile
	// them once with previously saved dashboard settings.
	RouterBaseURLRevision        string `mapstructure:"LILI_REV_ROUTER_BASE_URL"`
	RouterAPIKeyRevision         string `mapstructure:"LILI_REV_ROUTER_API_KEY"`
	RouterModelRevision          string `mapstructure:"LILI_REV_ROUTER_MODEL"`
	TelegramAllowedUsersRevision string `mapstructure:"LILI_REV_TELEGRAM_ALLOWED_USERS"`

	// Dedicated embeddings connection, when configured by the operator.
	EmbeddingEnabled bool   `mapstructure:"EMBEDDING_ENABLED"`
	EmbeddingModel   string `mapstructure:"EMBEDDING_MODEL"`
	EmbeddingSkills  *bool  `mapstructure:"EMBEDDING_SKILLS"`
	EmbeddingHistory *bool  `mapstructure:"EMBEDDING_HISTORY"`
	EmbeddingBaseURL string `mapstructure:"EMBEDDING_BASE_URL"`
	EmbeddingAPIKey  string `mapstructure:"EMBEDDING_API_KEY"`

	// Optional OpenAI-compatible speech-to-text endpoint.
	STTBaseURL string `mapstructure:"STT_BASE_URL"`
	STTAPIKey  string `mapstructure:"STT_API_KEY"`
	STTModel   string `mapstructure:"STT_MODEL"`

	WebUploadMaxMiB int `mapstructure:"WEB_UPLOAD_MAX_MIB"`

	// Telegram Bot configuration
	TelegramProxyURL     string `mapstructure:"TELEGRAM_PROXY_URL"`
	TelegramBotToken     string `mapstructure:"TELEGRAM_BOT_TOKEN"`
	TelegramAllowedUsers string `mapstructure:"TELEGRAM_ALLOWED_USERS"` // Comma-separated positive numeric Telegram user IDs

	// Agent persona and workspace paths
	SoulFilePath string `mapstructure:"SOUL_FILE_PATH"`
	WorkspaceDir string `mapstructure:"WORKSPACE_DIR"`

	// Agent behavioral & memory tuning
	AgentDefaultLanguage             string        `mapstructure:"AGENT_DEFAULT_LANGUAGE"`
	AgentContextWindow               int           `mapstructure:"AGENT_CONTEXT_WINDOW"`
	AgentCompactRatio                float64       `mapstructure:"AGENT_COMPACT_RATIO"`
	AgentMaxHistoryTurns             int           `mapstructure:"AGENT_MAX_HISTORY_TURNS"`
	AgentAutoCompressTokens          int           `mapstructure:"AGENT_AUTO_COMPRESS_TOKENS"`
	AgentMaxToolIterations           *int          `mapstructure:"AGENT_MAX_TOOL_ITERATIONS"`
	AgentCodeTimeoutSeconds          int           `mapstructure:"AGENT_CODE_TIMEOUT_SECONDS"`
	AgentBackgroundReviewEnabled     bool          `mapstructure:"AGENT_BACKGROUND_REVIEW_ENABLED"`
	AgentBackgroundMemoryReviewEvery int           `mapstructure:"AGENT_BACKGROUND_MEMORY_REVIEW_EVERY"`
	AgentBackgroundSkillReviewEvery  int           `mapstructure:"AGENT_BACKGROUND_SKILL_REVIEW_EVERY"`
	AgentPinnedMemoryRefreshIdle     time.Duration `mapstructure:"AGENT_PINNED_MEMORY_REFRESH_IDLE"`
}

func NewEnv() *Env {
	env := Env{}
	config := viper.New()
	config.SetConfigName(".env")
	config.SetConfigType("env")
	config.AddConfigPath(".")
	config.AddConfigPath("..")
	config.AddConfigPath("../..")
	config.AddConfigPath("../../..")
	config.SetDefault("AGENT_BACKGROUND_REVIEW_ENABLED", true)
	config.SetDefault("AGENT_BACKGROUND_MEMORY_REVIEW_EVERY", 10)
	config.SetDefault("AGENT_BACKGROUND_SKILL_REVIEW_EVERY", 15)

	// Allow environment variables to override .env
	config.AutomaticEnv()
	for _, field := range reflect.VisibleFields(reflect.TypeFor[Env]()) {
		if key := field.Tag.Get("mapstructure"); key != "" {
			_ = config.BindEnv(key, key)
		}
	}

	err := config.ReadInConfig()
	if err != nil {
		log.Println("Note: .env file not found or couldn't be read, relying on environment variables:", err)
	}
	const iterationLimitKey = "AGENT_MAX_TOOL_ITERATIONS"
	if strings.TrimSpace(config.GetString(iterationLimitKey)) == "" {
		config.Set(iterationLimitKey, DefaultAgentMaxToolIterations)
	}

	err = config.Unmarshal(&env)
	if err != nil {
		log.Fatal("Environment can't be loaded: ", err)
	}

	if env.MaxLoginSessions < 1 {
		env.MaxLoginSessions = 5
	}

	if env.ServerAddress == "" {
		env.ServerAddress = "127.0.0.1:8085"
	}

	if env.HostURL == "" && env.TLSCertFile == "" {
		host, _, err := net.SplitHostPort(env.ServerAddress)
		if err == nil && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()) {
			env.HostURL = "http://" + env.ServerAddress
		}
	}

	if env.DataDir == "" {
		env.DataDir = "data"
	}
	if env.DBPath == "" {
		env.DBPath = filepath.Join(env.DataDir, "lili.db")
	}

	if env.RouterBaseURL == "" {
		env.RouterBaseURL = "https://api.9router.com/v1"
	}
	env.RouterBaseURL = strings.TrimSuffix(env.RouterBaseURL, "/")

	if env.RouterModel == "" {
		env.RouterModel = "anthropic/claude-3.5-sonnet"
	}

	if env.WorkspaceDir == "" {
		env.WorkspaceDir = filepath.Join(env.DataDir, "workspace")
	}

	if env.AgentDefaultLanguage == "" {
		env.AgentDefaultLanguage = "en"
	}

	if env.AgentContextWindow <= 0 {
		env.AgentContextWindow = 128000
	}

	if env.AgentCompactRatio <= 0.0 || env.AgentCompactRatio >= 1.0 {
		env.AgentCompactRatio = 0.50
	}

	if env.AgentMaxHistoryTurns <= 0 {
		env.AgentMaxHistoryTurns = 200
	}

	if env.AgentAutoCompressTokens <= 0 {
		env.AgentAutoCompressTokens = int(float64(env.AgentContextWindow) * env.AgentCompactRatio) // e.g. 64,000 tokens
	}

	if env.AgentCodeTimeoutSeconds <= 0 {
		env.AgentCodeTimeoutSeconds = 120
	}

	env.SubPath = strings.Trim(strings.TrimSpace(env.SubPath), "/")
	if env.SubPath != "" {
		env.SubPath = "/" + env.SubPath
	}

	if len(env.JWTSecret) < 32 {
		log.Println("WARNING: JWT_SECRET should be set to a random value of at least 32 bytes")
	}

	return &env
}

// ToolIterationLimit resolves an optional environment override. Zero is unlimited.
func (env *Env) ToolIterationLimit() int {
	if env != nil && env.AgentMaxToolIterations != nil && *env.AgentMaxToolIterations >= 0 {
		return *env.AgentMaxToolIterations
	}
	return DefaultAgentMaxToolIterations
}

// TrustedProxyList splits TRUSTED_PROXIES for gin; gin validates the entries.
func (e *Env) TrustedProxyList() []string {
	out := make([]string, 0, 4)

	for _, entry := range strings.Split(e.TrustedProxies, ",") {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			out = append(out, trimmed)
		}
	}

	return out
}

func (e *Env) GetApiV1Url() string {
	return "/api/v1"
}

func (e *Env) GetApiV1UrlWithSubPath() string {
	return e.SubPath + e.GetApiV1Url()
}
