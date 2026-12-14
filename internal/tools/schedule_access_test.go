package tools

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/migrations"
	"github.com/stretchr/testify/require"
)

func TestCronToolsetsPersistAndEnforceSelection(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	ctx := scheduler.WithSession(t.Context(), "chat-example")
	for _, m := range migrations.GetAll() {
		require.NoError(t, m.Up(ctx, db, &envs.Env{}))
	}
	mgr := scheduler.NewManager(db)
	tool := NewScheduleTool(mgr)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"create_cron","name":"read-news","cron_expression":"@hourly","task_prompt":"read news","enabled_toolsets":["web"]}`))
	require.NoError(t, err)
	list := func() string {
		out, err := tool.Execute(ctx, json.RawMessage(`{"action":"list","name":"read-news"}`))
		require.NoError(t, err)
		return out.(string)
	}
	require.Contains(t, list(), "[web]")
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"set_toolsets","name":"read-news","enabled_toolsets":["typo"]}`))
	require.Error(t, err)
	require.Contains(t, list(), "[web]")
	registry := NewRegistry()
	registry.Register(tool)
	registry.Register(&WebSearchTool{})
	subset := scheduler.Toolsets{"web"}
	defs := registry.DefinitionsFor(subset)
	require.Len(t, defs, 1)
	require.Equal(t, "web_search", defs[0].Function.Name)
	require.Empty(t, registry.DefinitionsFor(scheduler.Toolsets{}))
	require.Len(t, registry.Definitions(), 2)
	_, err = registry.Execute(scheduler.WithRunContext(ctx, scheduler.RunContext{JobID: "job", EnabledToolsets: subset}), "schedule_task", json.RawMessage(`{"action":"list"}`))
	require.ErrorContains(t, err, "disabled")
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"set_toolsets","name":"read-news","enabled_toolsets":[]}`))
	require.NoError(t, err)
	require.Contains(t, list(), "[]")
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"set_toolsets","name":"read-news"}`))
	require.Error(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"set_toolsets","name":"read-news","enabled_toolsets":null}`))
	require.NoError(t, err)
	require.Contains(t, list(), "default")
}
