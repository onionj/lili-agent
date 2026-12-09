package settings

import (
	"database/sql"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/stretchr/testify/require"
)

func TestTranscriptionUsesActiveChatConnectionOrSeparateCredentials(t *testing.T) {
	st := Settings{RouterBaseURL: "https://api.openai.com/v1/", RouterAPIKey: "chat-key", RouterModel: "chat-model"}
	require.Empty(t, st.Transcriber().Model)

	st.STTEnabled = true
	voice := st.Transcriber()
	require.Equal(t, "https://api.openai.com/v1", voice.BaseURL)
	require.Equal(t, "chat-key", voice.APIKey)
	require.Equal(t, "gpt-transcribe", voice.Model)

	st.RouterBaseURL = "https://compatible.example/v1"
	st.RouterAPIKey = "rotated-key"
	require.Error(t, st.ValidateTranscription())
	st.STTModel = "speech-model"
	require.NoError(t, st.ValidateTranscription())
	require.Equal(t, "rotated-key", st.Transcriber().APIKey)

	st.STTBaseURL = "https://speech.example/v1"
	require.Empty(t, st.Transcriber().APIKey)
	st.STTAPIKey = "speech-key"
	require.Equal(t, "speech-key", st.Transcriber().APIKey)
	require.Equal(t, "https://speech.example/v1", st.Transcriber().BaseURL)

	st.STTBaseURL = "https://user:pass@speech.example/v1"
	require.Error(t, st.ValidateTranscription())
}

func TestTranscriptionSettingsPersistAndSurviveModelUpdates(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	env := &envs.Env{STTBaseURL: "https://speech.example/v1", STTAPIKey: "speech-key", STTModel: "speech-model"}
	store, err := NewStore(db, env)
	require.NoError(t, err)
	stale := store.Get()
	require.True(t, stale.STTEnabled)
	require.Equal(t, "speech-key", stale.Transcriber().APIKey)

	updated := stale
	updated.STTEnabled = false
	updated.STTBaseURL = ""
	updated.STTAPIKey = ""
	updated.STTModel = ""
	require.NoError(t, store.Update(t.Context(), updated))
	require.NoError(t, store.Patch(t.Context(), func(current *Settings) error {
		current.RouterModel = "new-chat-model"
		return nil
	}))
	reopened, err := NewStore(db, env)
	require.NoError(t, err)
	saved := reopened.Get()
	require.False(t, saved.STTEnabled)
	require.Empty(t, saved.STTModel)
	require.Empty(t, saved.STTBaseURL)
	require.Empty(t, saved.STTAPIKey)
	require.Equal(t, "new-chat-model", saved.RouterModel)
}
