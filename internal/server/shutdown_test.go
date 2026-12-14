package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestShutdownCancelsIdlePanelPoll(t *testing.T) {
	dir := t.TempDir()
	env := &envs.Env{
		DataDir: dir, WorkspaceDir: filepath.Join(dir, "workspace"),
		InitialAdminUser: "shutdown-test", InitialAdminPass: "test-password-only",
		JWTSecret: "test-only-signing-key-at-least-32-bytes",
	}
	ctx := t.Context()
	log := logger.NewDefault()
	db, err := database.New(ctx, filepath.Join(dir, "shutdown.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	s, err := New(env, db, cache, log, true)
	require.NoError(t, err)

	pollStarted := make(chan struct{})
	handler := s.httpServer.Handler
	s.httpServer.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panel/updates" && r.URL.Query().Get("timeout") == "30" {
			close(pollStarted)
		}
		handler.ServeHTTP(w, r)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer s.httpServer.Close()
	go s.httpServer.Serve(listener)
	base := "http://" + listener.Addr().String()

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar}
	login, err := client.PostForm(base+"/login", url.Values{
		"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass},
	})
	require.NoError(t, err)
	login.Body.Close()

	first, err := client.Get(base + "/panel/updates")
	require.NoError(t, err)
	var page agent.UpdatePage
	decodeErr := json.NewDecoder(first.Body).Decode(&page)
	first.Body.Close()
	require.NoError(t, decodeErr)
	require.NotEmpty(t, page.Cursor)

	pollCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet,
		base+"/panel/updates?timeout=30&cursor="+url.QueryEscape(page.Cursor), nil)
	require.NoError(t, err)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		if response, err := client.Do(req); err == nil {
			response.Body.Close()
		}
	}()
	select {
	case <-pollStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("long poll did not start")
	}

	stopped := make(chan error, 1)
	go func() { stopped <- s.Shutdown() }()
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		cancel()
		<-stopped
		t.Fatal("shutdown waited for an idle panel poll")
	}
	<-pollDone
}
