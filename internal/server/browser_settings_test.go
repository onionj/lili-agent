package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestPanelAndAgentSwitchBrowserWorkerWithoutRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	env := &envs.Env{DataDir: dir, WorkspaceDir: filepath.Join(dir, "workspace"), JWTSecret: strings.Repeat("x", 40), InitialAdminUser: "tester", InitialAdminPass: "test-only-admin-password"}
	db, err := database.New(ctx, filepath.Join(dir, "lili.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	server, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	var cookies []*http.Cookie
	post := func(path, origin string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		server.router.ServeHTTP(w, req)
		return w
	}
	login := post("/login", "http://example.com", url.Values{"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass}})
	require.Equal(t, 303, login.Code)
	cookies = login.Result().Cookies()
	const token = "test-worker-token-at-least-32-bytes"
	var calls atomic.Int32
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		calls.Add(1)
		w.Write([]byte(`[]`))
	}))
	defer worker.Close()
	form := url.Values{"browser_url": {worker.URL}, "previous_browser_url": {""}, "browser_token": {token}, "browser_enabled": {"true"}}
	require.False(t, server.browserClient.Enabled())
	require.Equal(t, 15, server.settingsStore.Get().BrowserIdleMinutes)
	form.Set("browser_idle_minutes", "0")
	require.Equal(t, 403, post("/settings/browser", "https://other.example", form).Code)
	saved := post("/settings/browser", "http://example.com", form)
	require.Equal(t, 200, saved.Code)
	require.NotContains(t, saved.Body.String(), token)
	require.Zero(t, server.settingsStore.Get().BrowserIdleMinutes)
	require.True(t, server.browserClient.Enabled())
	require.Equal(t, http.StatusForbidden, post("/settings/browser/terminate", "https://other.example", url.Values{"browser_id": {"421bcffc-349d-41b6-9a9d-b7fd54faabdd"}}).Code)
	require.Zero(t, calls.Load())
	_, err = server.browserClient.ListSessions(ctx)
	require.NoError(t, err)
	call := func(args string) error {
		_, err := server.agent.GetToolsRegistry().Execute(tools.WithBrowserAccess(ctx), "manage_settings", json.RawMessage(args))
		return err
	}
	require.Error(t, call(`{"action":"update","changes":[{"key":"browser_idle_minutes","value":-1}]}`))
	require.NoError(t, call(`{"action":"update","changes":[{"key":"browser_idle_minutes","value":60}]}`))
	require.Equal(t, 60, server.settingsStore.Get().BrowserIdleMinutes)
	require.NoError(t, call(`{"action":"update","changes":[{"key":"browser_enabled","value":false}]}`))
	_, err = server.browserClient.ListSessions(ctx)
	require.Error(t, err)
	require.NoError(t, call(`{"action":"update","changes":[{"key":"browser_enabled","value":true}]}`))
	_, err = server.browserClient.ListSessions(ctx)
	require.NoError(t, err)
	require.NoError(t, call(`{"action":"update","changes":[{"key":"browser_url","value":"https://other.example"}]}`))
	stale := post("/settings/browser", "http://example.com", form)
	require.Contains(t, stale.Body.String(), "address changed")
	require.Equal(t, "https://other.example", server.settingsStore.Get().BrowserURL)
	require.Empty(t, server.settingsStore.Get().BrowserToken)
	require.False(t, server.browserClient.Enabled())
	require.EqualValues(t, 2, calls.Load())
}
