package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/scheduler"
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

	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"schedule_idle_seconds","value":0},{"key":"schedule_model_seconds","value":180},{"key":"schedule_script_seconds","value":300}]}`))
	require.NoError(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"schedule_idle_seconds","value":10},{"key":"schedule_model_seconds","value":0}]}`))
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
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"update","changes":[{"key":"safety_guard_enabled","value":false},{"key":"model","value":"test"}]}`))
	require.Error(t, err)
	require.True(t, store.Get().SafetyGuardEnabled)
	require.NotEqual(t, "test", store.Get().RouterModel)
}

func TestManageSettingsChangesAreExplicitAndAtomic(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	env := &envs.Env{STTBaseURL: "https://voice.example/v1", STTAPIKey: "test-key", STTModel: "old-model"}
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	before := store.Get()
	require.NoError(t, store.Update(ctx, before))
	tool := NewManageSettingsTool(store)
	for _, invalid := range []string{
		`{"action":"update","default_language":"fa"}`,
		`{"action":"update","changes":[]}`,
		`{"action":"get","changes":[{"key":"default_language","value":"fa"}]}`,
		`{"action":"update","changes":[{"key":"default_language","value":"fa"},{"key":"router_api_key","value":"bad"}]}`,
		`{"action":"update","changes":[{"key":"default_language","value":"fa"},{"key":"default_language","value":"en"}]}`,
		`{"action":"update","changes":[{"key":"default_language","value":"fa"},{"key":"max_tool_iterations","value":-1}]}`,
		`{"action":"update","changes":[{"key":"stt_enabled","value":"false"}]}`,
		`{"action":"update","changes":[{"key":"stt_model","value":null}]}`,
		`{"action":"update","changes":[{"key":"stt_model"}]}`,
	} {
		_, err := tool.Execute(ctx, json.RawMessage(invalid))
		require.Error(t, err, invalid)
		require.Equal(t, before, store.Get())
	}

	var unchangedAt string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT updated_at FROM agent_settings WHERE key = 'stt_base_url'").Scan(&unchangedAt))
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"stt_model","value":"next-model"},{"key":"max_tool_iterations","value":0}]}`))
	require.NoError(t, err)
	reloaded, err := settings.NewStore(db, env)
	require.NoError(t, err)
	before.STTModel, before.MaxToolIterations = "next-model", 0
	require.Equal(t, before, reloaded.Get())
	var afterAt string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT updated_at FROM agent_settings WHERE key = 'stt_base_url'").Scan(&afterAt))
	require.Equal(t, unchangedAt, afterAt)
}

func TestManageSettingsSeparateProviderConnections(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	env := &envs.Env{
		RouterBaseURL: "https://chat.example/v1", RouterAPIKey: "chat-secret",
		EmbeddingBaseURL: "https://embedding.example/v1", EmbeddingAPIKey: "embedding-secret",
		STTBaseURL: "https://voice.example/v1", STTAPIKey: "speech-secret",
	}
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)
	call := func(body string) (any, error) {
		return tool.Execute(ctx, json.RawMessage(body))
	}
	_, err = call(`{"action":"update","changes":[{"key":"embedding_base_url","value":"https://embedding.example/v1/"}]}`)
	require.NoError(t, err)
	require.Equal(t, "embedding-secret", store.Get().EmbeddingAPIKey)
	require.Equal(t, "speech-secret", store.Get().STTAPIKey)
	require.Equal(t, "https://voice.example/v1", store.Get().STTBaseURL)
	require.Equal(t, "en", store.Get().DefaultLanguage)
	require.Equal(t, 1000, store.Get().MaxToolIterations)

	_, err = call(`{"action":"update","changes":[{"key":"embedding_base_url","value":" http://127.0.0.1:11434/v1/ "},{"key":"embedding_model","value":"bge-m3"},{"key":"embedding_enabled","value":true}]}`)
	require.NoError(t, err)
	_, err = call(`{"action":"update","changes":[{"key":"stt_base_url","value":"https://speech.example/v1/"},{"key":"stt_model","value":"whisper"},{"key":"stt_enabled","value":true}]}`)
	require.NoError(t, err)
	reloaded, err := settings.NewStore(db, env)
	require.NoError(t, err)
	got := reloaded.Get()
	embeddingURL, embeddingKey := got.EmbeddingConnection()
	require.Equal(t, "http://127.0.0.1:11434/v1", embeddingURL)
	require.Empty(t, embeddingKey)
	require.Equal(t, "bge-m3", got.EmbeddingModel)
	require.True(t, got.EmbeddingEnabled)
	require.Equal(t, "https://speech.example/v1", got.Transcriber().BaseURL)
	require.Equal(t, "whisper", got.Transcriber().Model)
	require.Empty(t, got.Transcriber().APIKey)
	result, err := NewManageSettingsTool(reloaded).Execute(ctx, json.RawMessage(`{"action":"get"}`))
	require.NoError(t, err)
	require.Equal(t, embeddingURL, result.(map[string]any)["embedding_base_url"])
	require.Equal(t, got.Transcriber().BaseURL, result.(map[string]any)["stt_base_url"])
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(payload), "secret")

	for _, invalid := range []string{
		`{"action":"update","changes":[{"key":"embedding_base_url","value":"file:///tmp/index"},{"key":"stt_model","value":"other"}]}`,
		`{"action":"update","changes":[{"key":"embedding_base_url","value":"/"}]}`,
		`{"action":"update","changes":[{"key":"stt_base_url","value":"https://user:pass@bad.example/v1"},{"key":"embedding_enabled","value":false}]}`,
		`{"action":"update","changes":[{"key":"stt_model","value":""}]}`,
	} {
		_, err = call(invalid)
		require.Error(t, err)
		require.Equal(t, got, store.Get())
	}

	_, err = call(`{"action":"update","changes":[{"key":"embedding_base_url","value":""}]}`)
	require.NoError(t, err)
	_, err = call(`{"action":"update","changes":[{"key":"stt_base_url","value":""}]}`)
	require.NoError(t, err)
	got = store.Get()
	embeddingURL, embeddingKey = got.EmbeddingConnection()
	require.Equal(t, env.RouterBaseURL, embeddingURL)
	require.Equal(t, env.RouterAPIKey, embeddingKey)
	require.Equal(t, env.RouterBaseURL, got.Transcriber().BaseURL)
	require.Equal(t, env.RouterAPIKey, got.Transcriber().APIKey)
}

func TestManageSettingsToolIterationLimitPersists(t *testing.T) {
	override, unlimited := 60, 0
	for _, tt := range []struct {
		name string
		env  *envs.Env
		want int
	}{
		{"default", nil, 1000},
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

			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"max_tool_iterations","value":150}]}`))
			require.NoError(t, err)
			reopened, err := settings.NewStore(db, nil)
			require.NoError(t, err)
			require.Equal(t, 150, reopened.Get().MaxToolIterations)

			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"max_tool_iterations","value":0}]}`))
			require.NoError(t, err)
			reopened, err = settings.NewStore(db, nil)
			require.NoError(t, err)
			require.Zero(t, reopened.Get().MaxToolIterations)
			_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"max_tool_iterations","value":-1}]}`))
			require.Error(t, err)
		})
	}
}

func TestManageBrowserConnection(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	env := &envs.Env{BrowserURL: "http://browser:9867", BrowserToken: strings.Repeat("x", 32)}
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)
	move := json.RawMessage(`{"action":"update","changes":[{"key":"browser_url","value":"https://worker.example/"}]}`)
	_, err = tool.Execute(t.Context(), move)
	require.Error(t, err)
	ctx := WithBrowserAccess(t.Context())
	out, err := tool.Execute(ctx, move)
	require.NoError(t, err)
	b, err := json.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(b), env.BrowserToken)
	again, err := settings.NewStore(db, env)
	require.NoError(t, err)
	out, err = NewManageSettingsTool(again).Execute(ctx, json.RawMessage(`{"action":"get"}`))
	require.NoError(t, err)
	require.Equal(t, "https://worker.example", out.(map[string]any)["browser_url"])
	require.Equal(t, false, out.(map[string]any)["browser_token_set"])
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"browser_enabled","value":true}]}`))
	require.Error(t, err)
}

func TestManageBrowserToken(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, &envs.Env{BrowserURL: "http://127.0.0.1:9867"})
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)
	ctx := WithBrowserAccess(t.Context())
	token := strings.Repeat("x", 32)
	enable := json.RawMessage(fmt.Sprintf(`{"action":"update","changes":[{"key":"browser_token","value":%q},{"key":"browser_enabled","value":true}]}`, token))
	_, err = tool.Execute(t.Context(), enable)
	require.ErrorContains(t, err, "authorized")
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"update","changes":[{"key":"browser_token","value":"short"},{"key":"browser_enabled","value":true}]}`))
	require.Error(t, err)
	require.False(t, store.Get().BrowserEnabled)
	require.Empty(t, store.Get().BrowserToken)

	result, err := tool.Execute(ctx, enable)
	require.NoError(t, err)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), token)
	require.Equal(t, "http://127.0.0.1:9867", store.Get().BrowserURL)
	require.Equal(t, token, store.Get().BrowserToken)
	require.True(t, store.Get().BrowserEnabled)

	newToken := strings.Repeat("y", 32)
	move := json.RawMessage(fmt.Sprintf(`{"action":"update","changes":[{"key":"browser_enabled","value":true},{"key":"browser_token","value":%q},{"key":"browser_url","value":"http://lili-pinchtab:9867/"}]}`, newToken))
	_, err = tool.Execute(ctx, move)
	require.NoError(t, err)
	reopened, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	require.Equal(t, "http://lili-pinchtab:9867", reopened.Get().BrowserURL)
	require.Equal(t, newToken, reopened.Get().BrowserToken)
	require.True(t, reopened.Get().BrowserEnabled)
}

func TestManageSettingsImportsCredentialsWithoutReturningThem(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	token := strings.Repeat("pinchtab-", 6)
	key := "synthetic-router-key"
	configPath := filepath.Join(dir, "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(`{"server":{"bind":"127.0.0.1","port":"9867"}}`), 0600))
	require.NoError(t, os.WriteFile("browser.env", []byte("PINCHTAB_CONFIG="+configPath+"\nPINCHTAB_TOKEN="+token+"\n"), 0600))
	require.NoError(t, os.WriteFile(".env", []byte("ROUTER_BASE_URL=https://router.example/v1\nROUTER_API_KEY="+key+"\nEMBEDDING_BASE_URL=https://embed.example/v1\nEMBEDDING_API_KEY=embed-fixture\nSTT_BASE_URL=https://stt.example/v1\nSTT_API_KEY=stt-fixture\n"), 0600))
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, &envs.Env{
		BrowserURL: "http://127.0.0.1:9867", RouterBaseURL: "https://router.example/v1",
		EmbeddingBaseURL: "https://embed.example/v1", STTBaseURL: "https://stt.example/v1",
	})
	require.NoError(t, err)
	tool := NewManageSettingsTool(store)
	ctx := WithBrowserAccess(t.Context())
	browser := json.RawMessage(`{"action":"import_credential","credential":"browser_token"}`)
	router := json.RawMessage(`{"action":"import_credential","credential":"router_api_key"}`)

	_, err = tool.Execute(t.Context(), browser)
	require.ErrorContains(t, err, "authorized")
	_, err = tool.Execute(scheduler.WithRunContext(ctx, scheduler.RunContext{JobID: "scheduled"}), browser)
	require.ErrorContains(t, err, "authorized")
	require.NoError(t, os.Chmod("browser.env", 0644))
	_, err = tool.Execute(ctx, browser)
	require.Error(t, err)
	require.False(t, store.Get().BrowserEnabled)
	require.NoError(t, os.Chmod("browser.env", 0600))
	for _, args := range []json.RawMessage{
		browser,
		router,
		json.RawMessage(`{"action":"import_credential","credential":"embedding_api_key"}`),
		json.RawMessage(`{"action":"import_credential","credential":"stt_api_key"}`),
	} {
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		out, err := json.Marshal(result)
		require.NoError(t, err)
		require.NotContains(t, string(out), token)
		require.NotContains(t, string(out), key)
		require.NotContains(t, string(out), "embed-fixture")
		require.NotContains(t, string(out), "stt-fixture")
	}
	reopened, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	require.True(t, reopened.Get().BrowserEnabled)
	require.Equal(t, token, reopened.Get().BrowserToken)
	require.Equal(t, key, reopened.Get().RouterAPIKey)
	require.Equal(t, "embed-fixture", reopened.Get().EmbeddingAPIKey)
	require.Equal(t, "stt-fixture", reopened.Get().STTAPIKey)
	require.NoError(t, store.Patch(ctx, func(st *settings.Settings) error {
		st.RouterBaseURL = "https://different.example/v1"
		st.RouterAPIKey = ""
		return nil
	}))
	_, err = tool.Execute(ctx, router)
	require.ErrorContains(t, err, "does not match")
	require.Empty(t, store.Get().RouterAPIKey)
}
