package handlers_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestPanelEmbeddingModelSettings(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t, &mockLLMClient{reply: "ok"})
	defer cleanup()
	env := &envs.Env{WorkspaceDir: t.TempDir(), RouterBaseURL: "http://router.invalid/v1", EmbeddingBaseURL: "http://embed.invalid/v1"}
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	handlers.NewWebHandler(ag, nil, nil, store, env, logger.NewDefault()).RegisterRoutes(router)
	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/settings?lang=en", nil))
	require.Equal(t, 200, page.Code)
	require.Contains(t, page.Body.String(), "/settings/account")
	require.NotContains(t, page.Body.String(), "account-settings-action")
	require.Contains(t, page.Body.String(), "/settings/embedding/test")
	_, searchCard, found := strings.Cut(page.Body.String(), `aria-labelledby="semantic-search-title"`)
	require.True(t, found, "semantic search needs its own settings section")
	searchCard, _, _ = strings.Cut(searchCard, "</section>")
	for _, field := range []string{"embedding_enabled", "embedding_model", "embedding_history", "embedding_skills", "vector_backend", "/settings/embedding/status"} {
		require.Contains(t, searchCard, field)
	}
	require.NotContains(t, searchCard, "pinned_memory_chars")
	for _, field := range []string{"embedding_base_url", "embedding_api_key", "embedding_skills", "embedding_history", "embedding_model", "embedding_enabled", "vector_backend", "SQLite", "embed.invalid", "rebuild", "embedding-help"} {
		require.Contains(t, page.Body.String(), field)
	}
	post := func(values url.Values) int {
		values.Set("router_base_url", env.RouterBaseURL)
		req := httptest.NewRequest(http.MethodPost, "/settings/save", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	require.Equal(t, 400, post(url.Values{"embedding_enabled": {"true"}, "embedding_model": {" "}}))
	require.False(t, store.Get().EmbeddingEnabled)
	require.Equal(t, 400, post(url.Values{"vector_backend": {"unknown"}}))
	require.Equal(t, "sqlite", store.Get().VectorBackend)
	require.True(t, store.Get().EmbeddingHistory)
	require.Equal(t, 200, post(url.Values{"embedding_sources_present": {"true"}, "embedding_history": {"true"}, "embedding_skills": {"true"}}))
	for _, model := range []string{"first", "second"} {
		require.Equal(t, 200, post(url.Values{"embedding_enabled": {"true"}, "embedding_model": {" " + model + " "}, "vector_backend": {"sqlite"}}))
		require.Equal(t, 200, post(url.Values{}))
		reopened, err := settings.NewStore(db, env)
		require.NoError(t, err)
		require.True(t, reopened.Get().EmbeddingEnabled)
		require.True(t, reopened.Get().EmbeddingHistory)
		require.True(t, reopened.Get().EmbeddingSkills)
		require.Equal(t, model, reopened.Get().EmbeddingModel)
	}
	require.Equal(t, 200, post(url.Values{"embedding_enabled": {"false"}, "embedding_model": {""}}))
	require.False(t, store.Get().EmbeddingEnabled)
	require.Empty(t, store.Get().EmbeddingModel)
	require.Equal(t, 200, post(url.Values{"embedding_sources_present": {"true"}}))
	require.False(t, store.Get().EmbeddingHistory)
	require.False(t, store.Get().EmbeddingSkills)
	// Credentials follow the saved endpoint, including after restart and explicit clearing.
	check := func(base, key string) {
		reopened, err := settings.NewStore(db, env)
		require.NoError(t, err)
		gotBase, gotKey := reopened.Get().EmbeddingConnection()
		require.Equal(t, base, gotBase)
		require.Equal(t, key, gotKey)
	}
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {"http://127.0.0.1:11434/v1/"}, "embedding_api_key": {"fixture-secret"}}))
	check("http://127.0.0.1:11434/v1", "fixture-secret")
	page = httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/settings?lang=en", nil))
	require.NotContains(t, page.Body.String(), "fixture-secret")
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {"http://127.0.0.1:11434/v1"}, "embedding_api_key": {""}}))
	check("http://127.0.0.1:11434/v1", "fixture-secret")
	require.Equal(t, 400, post(url.Values{"embedding_base_url": {"http://user:password@other.invalid/v1"}}))
	check("http://127.0.0.1:11434/v1", "fixture-secret")
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {"https://new.invalid/v1"}}))
	check("https://new.invalid/v1", "")
	// A draft URL can be queried before saving. A stored key must not travel with it.
	received := make(chan string, 2)
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		received <- r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"bge-m3"}]}`))
	}))
	defer catalog.Close()
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {"https://new.invalid/v1"}, "embedding_api_key": {"old-secret"}}))
	for _, key := range []string{"", "draft-key"} {
		form := url.Values{"embedding_base_url": {catalog.URL + "/v1"}, "embedding_api_key": {key}, "router_api_key": {"chat-secret"}}
		req := httptest.NewRequest(http.MethodPost, "/settings/embedding/models", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Contains(t, w.Body.String(), "bge-m3")
		if key == "" {
			require.Empty(t, <-received)
		} else {
			require.Equal(t, "Bearer draft-key", <-received)
		}
	}
	check("https://new.invalid/v1", "old-secret")
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {"https://new.invalid/v1"}, "clear_embedding_api_key": {"true"}}))
	check("https://new.invalid/v1", "")
	require.Equal(t, 200, post(url.Values{"embedding_base_url": {""}}))
	check(env.RouterBaseURL, env.RouterAPIKey)

}

func TestPanelEmbeddingProbeWithDraftSettings(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t, &mockLLMClient{reply: "ok"})
	defer cleanup()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models/embedding":
			_, _ = w.Write([]byte(`{"data":[{"id":"fixture/embed"}]}`))
		case "/v1/embeddings":
			var in struct {
				Model string
				Input []string
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Input) != 1 || in.Input[0] != "connection test" {
				http.Error(w, "bad request", 400)
				return
			}
			switch in.Model {
			case "fixture/embed":
				if r.Header.Get("Authorization") != "Bearer fixture" {
					http.Error(w, "bad key", 401)
					return
				}
				_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.5,0.1]}]}`))
			case "invalid":
				_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0,0]}]}`))
			default:
				http.Error(w, "private-upstream-detail", 404)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	env := &envs.Env{RouterBaseURL: upstream.URL + "/v1", RouterAPIKey: "fixture"}
	handlers.NewWebHandler(ag, nil, nil, nil, env, logger.NewDefault()).RegisterRoutes(router)
	post := func(path string, form url.Values) string {
		req := httptest.NewRequest("POST", "/settings/embedding/"+path+"?lang=en", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "private-upstream-detail")
		return w.Body.String()
	}
	require.Contains(t, post("models", nil), "fixture/embed")
	require.Contains(t, post("test", url.Values{"embedding_model": {"fixture/embed"}}), "2 dimensions")
	require.Contains(t, post("test", url.Values{"embedding_model": {"absent"}}), "HTTP 404")
	require.Contains(t, post("test", url.Values{"embedding_model": {"invalid"}}), "valid vector")
	require.Contains(t, post("test", nil), "Choose an embedding model")
	require.Contains(t, post("test", url.Values{"embedding_model": {"fixture/embed"}, "embedding_base_url": {upstream.URL + "/v1"}}), "HTTP 401")
}
