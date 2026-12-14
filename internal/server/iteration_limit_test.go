package server

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestManageSettingsDisablesIterationLimitAcrossRestarts(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	env := &envs.Env{
		DataDir: data, WorkspaceDir: filepath.Join(data, "workspace"),
		JWTSecret: "test-only-signing-key-at-least-32-bytes",
	}
	db, err := database.New(ctx, filepath.Join(data, "lili.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	s, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	require.Equal(t, 1000, s.agent.GetConfig().MaxIterations)
	registry := s.agent.GetToolsRegistry()
	_, err = registry.Execute(ctx, "manage_settings", json.RawMessage(`{"action":"update","changes":[{"key":"max_tool_iterations","value":0}]}`))
	require.NoError(t, err)
	require.Equal(t, agent.UnlimitedIterations, s.agent.GetConfig().MaxIterations)

	restarted, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	require.Equal(t, agent.UnlimitedIterations, restarted.agent.GetConfig().MaxIterations)
	_, err = restarted.agent.GetToolsRegistry().Execute(ctx, "manage_settings", json.RawMessage(`{"action":"update","changes":[{"key":"max_tool_iterations","value":240}]}`))
	require.NoError(t, err)
	require.Equal(t, 240, restarted.agent.GetConfig().MaxIterations)
}
