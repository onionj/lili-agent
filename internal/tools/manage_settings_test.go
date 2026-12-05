package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/migrations"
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

func TestManageSettingsToolIterationLimitPersists(t *testing.T) {
	override, unlimited := 60, 0
	for _, tt := range []struct {
		name string
		env  *envs.Env
		want int
	}{
		{"default", nil, 100},
		{"explicit override", &envs.Env{AgentMaxToolIterations: &override}, 60},
		{"environment disables the limit", &envs.Env{AgentMaxToolIterations: &unlimited}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := sql.Open("sqlite", ":memory:")
			require.NoError(t, err)
			defer db.Close()
			db.SetMaxOpenConns(1)
			require.NoError(t, (&migrations.Migration001{}).Up(ctx, db, tt.env))
			store, err := settings.NewStore(db, tt.env)
			require.NoError(t, err)
			tool := NewManageSettingsTool(store)
			result, err := tool.Execute(ctx, json.RawMessage(`{"action":"get"}`))
			require.NoError(t, err)
			require.Equal(t, tt.want, result.(map[string]any)["max_tool_iterations"])

			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","max_tool_iterations":150}`))
			require.NoError(t, err)
			reopened, err := settings.NewStore(db, nil)
			require.NoError(t, err)
			require.Equal(t, 150, reopened.Get().MaxToolIterations)

			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","max_tool_iterations":0}`))
			require.NoError(t, err)
			reopened, err = settings.NewStore(db, nil)
			require.NoError(t, err)
			require.Zero(t, reopened.Get().MaxToolIterations)
			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","max_tool_iterations":-1}`))
			require.Error(t, err)
		})
	}
}
