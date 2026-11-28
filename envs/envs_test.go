package envs

import (
	"path/filepath"
	"testing"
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

	env := NewEnv()
	if env.ServerAddress != "0.0.0.0:8085" || env.InitialAdminUser != "fixture-admin" ||
		env.InitialAdminPass != "only-for-environment-test" || !env.CaptchaEnabled ||
		env.JWTSecret != "only-for-environment-test-at-least-32-bytes" {
		t.Fatal("service environment was not loaded")
	}
	if env.DBPath != filepath.Join(data, "lili.db") || env.WorkspaceDir != filepath.Join(data, "workspace") {
		t.Fatal("persistent paths were not resolved from LILI_DATA_DIR")
	}
}
