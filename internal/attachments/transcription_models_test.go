package attachments

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTranscriptionCatalogAndLiveProbe(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"chat"},{"id":"gpt-transcribe"},{"id":"custom","kind":"stt"}]}`)
		case "/v1/models/stt":
			_, _ = io.WriteString(w, `{"data":[{"id":"custom"},{"id":"gemini/speech"}]}`)
		case "/v1/audio/transcriptions":
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer r.MultipartForm.RemoveAll()
			defer file.Close()
			audio, err := io.ReadAll(file)
			if err != nil || len(audio) < 1000 || string(audio[:4]) != "RIFF" {
				t.Error("expected a built-in WAV sample")
			}
			if r.FormValue("model") != "custom" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"text":"The blue bicycle is outside."}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	client := Transcriber{BaseURL: provider.URL + "/v1", APIKey: "fixture", Model: "custom"}
	models, err := client.ListTranscriptionModels(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"custom", "gemini/speech", "gpt-transcribe"}, models.Suggested)
	require.Equal(t, []string{"chat"}, models.Other)
	require.NoError(t, client.TestTranscription(t.Context()))
	client.Model = "unavailable"
	require.ErrorContains(t, client.TestTranscription(t.Context()), "503")
}
