package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/web/templates"
	"github.com/stretchr/testify/require"
)

func TestChatRunsWhenOptionalVectorBackendIsUnavailable(t *testing.T) {
	for _, fault := range []string{"provider-offline", "broken-index"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/embeddings") {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Chat is working."},"finish_reason":"stop"}]}`)
			}))
			defer api.Close()
			dir := t.TempDir()
			env := &envs.Env{DataDir: dir, WorkspaceDir: filepath.Join(dir, "workspace"), RouterBaseURL: api.URL, RouterAPIKey: "test", RouterModel: "fixture", InitialAdminUser: "fixture", InitialAdminPass: "fixture-password", JWTSecret: strings.Repeat("x", 32)}
			db, err := database.New(ctx, filepath.Join(dir, "main.sqlite"))
			require.NoError(t, err)
			defer db.Close(ctx)
			// Keep chat metadata jobs from opening a new WAL connection during fixture teardown.
			db.SQL.SetMaxOpenConns(1)
			log := logger.NewDefault()
			_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
			require.NoError(t, err)
			cache := database.NewCacheManager()
			defer cache.Close()
			if fault == "broken-index" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "vectors.sqlite"), []byte("not a database"), 0600))
			}
			s, err := New(env, db, cache, log, true)
			require.NoError(t, err)
			defer s.vectors.Close()
			registry := s.agent.GetToolsRegistry()
			_, err = registry.Execute(ctx, "manage_settings", []byte(`{"action":"update","changes":[{"key":"embedding_model","value":"test"},{"key":"embedding_enabled","value":true}]}`))
			require.NoError(t, err)
			require.Eventually(t, func() bool { return s.vectors.Status() == "unavailable" }, 3*time.Second, 10*time.Millisecond)
			resp, err := s.agent.Process(ctx, "chat-vector-outage", "hello")
			require.NoError(t, err)
			require.Equal(t, "Chat is working.", resp.Content)
		})
	}
}

func TestEmbeddingUsageSeparatesReportedTokensFromChatCache(t *testing.T) {
	ctx := t.Context()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Input) != 1 {
			w.WriteHeader(400)
			return
		}
		switch in.Input[0] {
		case "connection test":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}],"usage":{"total_tokens":3}}`)
		case "test query":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}]}`)
		default:
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]}],"usage":{"prompt_tokens":7,"total_tokens":7}}`)
		}
	}))
	defer api.Close()
	dir := t.TempDir()
	env := &envs.Env{DataDir: dir, WorkspaceDir: filepath.Join(dir, "workspace"), RouterBaseURL: api.URL, RouterAPIKey: "test", RouterModel: "fixture", InitialAdminUser: "fixture", InitialAdminPass: "fixture-password", JWTSecret: strings.Repeat("x", 32)}
	db, err := database.New(ctx, filepath.Join(dir, "main.sqlite"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	s, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	defer s.vectors.Close()
	tracker := s.agent.GetTokenTracker()
	require.NoError(t, tracker.RecordLog(ctx, "chat", "chat-model", "hi", llm.Usage{PromptTokens: 20, TotalTokens: 20, PromptTokensDetails: &llm.PromptTokensDetails{CachedTokens: 10}}, 10, 0))
	require.NoError(t, s.agent.GetMemoryManager().Save(ctx, "one synthetic fact"))
	_, err = s.agent.GetToolsRegistry().Execute(ctx, "manage_settings", []byte(`{"action":"update","changes":[{"key":"embedding_model","value":"synthetic-vector"},{"key":"embedding_enabled","value":true},{"key":"embedding_skills","value":false},{"key":"embedding_history","value":false}]}`))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return s.vectors.Status() == "ready" }, 3*time.Second, 10*time.Millisecond)
	_, _, err = s.vectors.Search(ctx, embedding.Filter{Collection: embedding.Facts}, "test query", 5)
	require.NoError(t, err)
	summary, err := tracker.GetSummary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 30, summary.TotalTokens)
	require.Equal(t, 50.0, summary.CacheHitPercentage)
	var out strings.Builder
	require.NoError(t, templates.TokensPage(summary, nil, templates.PanelPage{Number: 1}).Render(ctx, &out))
	require.Contains(t, out.String(), "synthetic-vector")
	require.Len(t, summary.EmbeddingModels, 1)
	counts := summary.EmbeddingModels[0]
	require.EqualValues(t, 10, counts.Tokens)
	require.EqualValues(t, 3, counts.Requests)
	require.EqualValues(t, 1, counts.Unreported)
}
