package settings_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/migrations"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestInstallerEditsOverrideOnlyChangedPanelSettingsOnce(t *testing.T) {
	t.Chdir(t.TempDir())
	const initial = "TELEGRAM_ALLOWED_USERS=42\nTELEGRAM_BOT_TOKEN=17:test\nROUTER_MODEL=first\nROUTER_BASE_URL=http://localhost:7000/v1\nROUTER_API_KEY=fixture\n"
	for _, key := range []string{"TELEGRAM_ALLOWED_USERS", "TELEGRAM_BOT_TOKEN", "ROUTER_MODEL", "ROUTER_BASE_URL", "ROUTER_API_KEY", "LILI_REV_TELEGRAM_ALLOWED_USERS", "LILI_REV_ROUTER_MODEL", "LILI_REV_ROUTER_BASE_URL", "LILI_REV_ROUTER_API_KEY"} {
		t.Setenv(key, "")
	}
	require.NoError(t, os.WriteFile(".env", []byte(initial), 0600))
	env := envs.NewEnv()
	require.Equal(t, "17:test", env.TelegramBotToken)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, (&migrations.Migration001{}).Up(context.Background(), db, env))
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	st := store.Get()
	require.Equal(t, "42", st.TelegramAllowedUsers)
	require.Equal(t, "first", st.RouterModel)
	require.Equal(t, "http://localhost:7000/v1", st.RouterBaseURL)
	require.Equal(t, "fixture", st.RouterAPIKey)
	st.RouterBaseURL = "http://localhost:8000/v1"
	st.RouterAPIKey = "panel"
	st.RouterModel = "panel-first"
	require.NoError(t, store.Update(context.Background(), st))

	edited := strings.NewReplacer("USERS=42", "USERS=84", "MODEL=first", "MODEL=second").Replace(initial)
	edited += "LILI_REV_TELEGRAM_ALLOWED_USERS=rev-a\nLILI_REV_ROUTER_MODEL=rev-b\n"
	require.NoError(t, os.WriteFile(".env", []byte(edited), 0600))
	store, err = settings.NewStore(db, envs.NewEnv())
	require.NoError(t, err)
	st = store.Get()
	require.Equal(t, "84", st.TelegramAllowedUsers)
	require.Equal(t, "second", st.RouterModel)
	require.Equal(t, "http://localhost:8000/v1", st.RouterBaseURL)
	require.Equal(t, "panel", st.RouterAPIKey)

	st.RouterModel = "panel-second"
	st.TelegramAllowedUsers = ""
	require.NoError(t, store.Update(context.Background(), st))
	store, err = settings.NewStore(db, envs.NewEnv())
	require.NoError(t, err)
	require.Equal(t, "panel-second", store.Get().RouterModel)
	require.Empty(t, store.Get().TelegramAllowedUsers)
}

func TestSettingsPatchPreservesOperatorAccess(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	env := &envs.Env{TelegramAllowedUsers: "42", RouterAPIKey: "original"}
	require.NoError(t, (&migrations.Migration001{}).Up(ctx, db, env))
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	stale := store.Get()
	operator := stale
	operator.TelegramAllowedUsers = ""
	operator.RouterAPIKey = "rotated"
	operator.EmbeddingHistory = false
	require.NoError(t, store.Update(ctx, operator))
	require.NoError(t, store.Patch(ctx, func(current *settings.Settings) error {
		current.RouterModel = "new-model"
		return nil
	}))
	reopened, err := settings.NewStore(db, env)
	require.NoError(t, err)
	require.Empty(t, reopened.Get().TelegramAllowedUsers)
	require.Equal(t, "rotated", reopened.Get().RouterAPIKey)
	require.False(t, reopened.Get().EmbeddingHistory)
	require.Equal(t, "new-model", reopened.Get().RouterModel)
}
