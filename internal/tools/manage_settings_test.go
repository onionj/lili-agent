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
	_, err = call(`{"action":"update_embedding","embedding_base_url":"https://embedding.example/v1/","stt_base_url":"","stt_enabled":false,"max_tool_iterations":0,"default_language":"fa"}`)
	require.NoError(t, err)
	require.Equal(t, "embedding-secret", store.Get().EmbeddingAPIKey)
	require.Equal(t, "speech-secret", store.Get().STTAPIKey)
	require.Equal(t, "https://voice.example/v1", store.Get().STTBaseURL)
	require.Equal(t, "en", store.Get().DefaultLanguage)
	require.Equal(t, 100, store.Get().MaxToolIterations)

	_, err = call(`{"action":"update_embedding","embedding_base_url":" http://127.0.0.1:11434/v1/ ","embedding_model":"bge-m3","embedding_enabled":true}`)
	require.NoError(t, err)
	_, err = call(`{"action":"update_stt","stt_base_url":"https://speech.example/v1/","stt_model":"whisper","stt_enabled":true,"embedding_base_url":"","embedding_enabled":false}`)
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
		`{"action":"update_embedding","embedding_base_url":"file:///tmp/index","stt_model":"other"}`,
		`{"action":"update_embedding","embedding_base_url":"/"}`,
		`{"action":"update_stt","stt_base_url":"https://user:pass@bad.example/v1","embedding_enabled":false}`,
		`{"action":"update_stt","stt_model":""}`,
	} {
		_, err = call(invalid)
		require.Error(t, err)
		require.Equal(t, got, store.Get())
	}

	_, err = call(`{"action":"update","embedding_base_url":"","stt_base_url":"","embedding_enabled":false,"stt_enabled":false}`)
	require.ErrorContains(t, err, "use update_embedding or update_stt")
	_, err = call(`{"action":"update","default_language":"en","embedding_base_url":"","stt_base_url":"","embedding_enabled":false,"stt_enabled":false}`)
	require.NoError(t, err)
	require.Equal(t, got, store.Get())

	_, err = call(`{"action":"update_embedding","embedding_base_url":""}`)
	require.NoError(t, err)
	_, err = call(`{"action":"update_stt","stt_base_url":""}`)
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
