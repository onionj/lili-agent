package envs

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNewEnvUsesServiceEnvironmentWithoutDotenv(t *testing.T) {
	t.Chdir(t.TempDir())
	data := filepath.Join(t.TempDir(), "lili")
	t.Setenv("LILI_DATA_DIR", data)
	t.Setenv("DB_PATH", "")
	t.Setenv("WORKSPACE_DIR", "")
	t.Setenv("SERVER_ADDRESS", "0.0.0.0:8085")
	t.Setenv("INITIAL_ADMIN_USER", "fixture-admin")
	t.Setenv("INITIAL_ADMIN_PASS", "only-for-environment-test")
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	t.Setenv("CAPTCHA_ENABLED", "true")
	t.Setenv("AGENT_PINNED_MEMORY_REFRESH_IDLE", "45m")

	env := NewEnv()
	if env.ServerAddress != "0.0.0.0:8085" || env.InitialAdminUser != "fixture-admin" ||
		env.InitialAdminPass != "only-for-environment-test" || !env.CaptchaEnabled ||
		env.JWTSecret != "only-for-environment-test-at-least-32-bytes" {
		t.Fatal("service environment was not loaded")
	}
	if env.DBPath != filepath.Join(data, "lili.db") || env.WorkspaceDir != filepath.Join(data, "workspace") {
		t.Fatal("persistent paths were not resolved from LILI_DATA_DIR")
	}
	if env.AgentPinnedMemoryRefreshIdle != 45*time.Minute {
		t.Fatalf("pinned memory idle interval = %s, want 45m", env.AgentPinnedMemoryRefreshIdle)
	}
}

func TestPanelURLWithProxyOrLocalListener(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	for _, tc := range []struct{ listen, origin, cert, want string }{
		{"127.0.0.1:8085", "https://panel.example.org", "", "https://panel.example.org"},
		{"127.0.0.1:8085", "http://localhost:9876", "", "http://localhost:9876"},
		{"[::1]:8086", "", "", "http://[::1]:8086"},
		{"0.0.0.0:8085", "", "", ""},
		{"127.0.0.1:8443", "", "/test/cert.pem", ""},
	} {
		t.Setenv("SERVER_ADDRESS", tc.listen)
		t.Setenv("HOST_URL", tc.origin)
		t.Setenv("TLS_CERT_FILE", tc.cert)
		if got := NewEnv().HostURL; got != tc.want {
			t.Errorf("listen %q, origin %q, cert %q: got %q, want %q", tc.listen, tc.origin, tc.cert, got, tc.want)
		}
	}
}

func TestNewEnvNormalizesSubPathIndependentlyOfHostURL(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	for _, tc := range []struct {
		name string
		host string
		path string
		want string
	}{
		{"without host", "", "panel/", "/panel/api/v1"},
		{"with trailing host slash", "https://example.org/", "panel", "/panel/api/v1"},
		{"already normalized", "https://example.org", "/panel", "/panel/api/v1"},
		{"root", "https://example.org", "/", "/api/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOST_URL", tc.host)
			t.Setenv("SUB_PATH", tc.path)
			if got := NewEnv().GetApiV1UrlWithSubPath(); got != tc.want {
				t.Fatalf("prefixed API path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewEnvBackgroundReviewCadence(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	for _, tc := range []struct {
		name, enabled, memory, skill string
		wantEnabled                  bool
		wantMemory, wantSkill        int
	}{
		{"default", "", "", "", true, 10, 50},
		{"memory disabled", "", "0", "12", true, 0, 12},
		{"skill disabled", "", "15", "0", true, 15, 0},
		{"automatic reviews disabled", "false", "", "", false, 10, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_BACKGROUND_REVIEW_ENABLED", tc.enabled)
			t.Setenv("AGENT_BACKGROUND_MEMORY_REVIEW_EVERY", tc.memory)
			t.Setenv("AGENT_BACKGROUND_SKILL_REVIEW_EVERY", tc.skill)
			env := NewEnv()
			if env.AgentBackgroundReviewEnabled != tc.wantEnabled ||
				env.AgentBackgroundMemoryReviewEvery != tc.wantMemory ||
				env.AgentBackgroundSkillReviewEvery != tc.wantSkill {
				t.Fatalf("background review enabled/memory/skill = %t/%d/%d, want %t/%d/%d",
					env.AgentBackgroundReviewEnabled, env.AgentBackgroundMemoryReviewEvery, env.AgentBackgroundSkillReviewEvery,
					tc.wantEnabled, tc.wantMemory, tc.wantSkill)
			}
		})
	}
}

func TestNewEnvToolIterationDefaultAndOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	for _, tt := range []struct {
		name, value string
		want        int
	}{
		{"default", "", 1000},
		{"override", "60", 60},
		{"unlimited", "0", 0},
		{"invalid negative uses default", "-2", 1000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT_MAX_TOOL_ITERATIONS", tt.value)
			if got := NewEnv().ToolIterationLimit(); got != tt.want {
				t.Fatalf("tool iteration limit = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDotenvToolIterationLimitDistinguishesBlankFromZero(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("AGENT_MAX_TOOL_ITERATIONS", "")
	t.Setenv("JWT_SECRET", "only-for-environment-test-at-least-32-bytes")
	for _, tt := range []struct {
		value string
		want  int
	}{{"", 1000}, {`" "`, 1000}, {"0", 0}} {
		if err := os.WriteFile(".env", []byte("AGENT_MAX_TOOL_ITERATIONS="+tt.value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := NewEnv().ToolIterationLimit(); got != tt.want {
			t.Errorf("dot-env value %q resolved to %d, want %d", tt.value, got, tt.want)
		}
	}
}

func TestNewEnvEmbeddingInstallConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("EMBEDDING_ENABLED", "true")
	t.Setenv("EMBEDDING_HISTORY", "false")
	t.Setenv("EMBEDDING_SKILLS", "true")
	t.Setenv("EMBEDDING_MODEL", "bge-m3")
	t.Setenv("EMBEDDING_BASE_URL", "http://127.0.0.1:11434/v1")
	env := NewEnv()
	if !env.EmbeddingEnabled || env.EmbeddingModel != "bge-m3" || env.EmbeddingBaseURL != "http://127.0.0.1:11434/v1" || env.EmbeddingSkills == nil || !*env.EmbeddingSkills || env.EmbeddingHistory == nil || *env.EmbeddingHistory {
		t.Fatal("embedding configuration was not loaded from the environment")
	}
}
