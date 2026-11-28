package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/onionj/lili-agent/internal/settings"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestManageSettingsScheduledTimeoutsPersist(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)

	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","schedule_idle_seconds":0,"schedule_model_seconds":180,"schedule_script_seconds":300}`))
	require.NoError(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","schedule_idle_seconds":10,"schedule_model_seconds":0}`))
	require.Error(t, err)

	reloaded, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	result, err := NewManageSettingsTool(reloaded).Execute(ctx, json.RawMessage(`{"action":"get"}`))
	require.NoError(t, err)
	require.Equal(t, 0, result.(map[string]any)["schedule_idle_seconds"])
	require.Equal(t, 180, result.(map[string]any)["schedule_model_seconds"])
	require.Equal(t, 300, result.(map[string]any)["schedule_script_seconds"])
}

func TestModelCannotChangeSafetyGuard(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"update","safety_guard_enabled":false,"model":"test"}`))
	require.Error(t, err)
	require.True(t, store.Get().SafetyGuardEnabled)
	require.NotEqual(t, "test", store.Get().RouterModel)
}
