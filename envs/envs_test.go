package envs

import (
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
		{"default", "", "", "", true, 10, 15},
		{"memory disabled", "", "0", "12", true, 0, 12},
		{"skill disabled", "", "15", "0", true, 15, 0},
		{"automatic reviews disabled", "false", "", "", false, 10, 15},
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
