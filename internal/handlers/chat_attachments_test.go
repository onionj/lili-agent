package handlers_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type attachmentModel struct {
	mockLLMClient
	requests chan llm.ChatRequest
}

func (m *attachmentModel) ChatStream(ctx context.Context, req llm.ChatRequest, onChunk func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	m.requests <- req
	return m.mockLLMClient.ChatStream(ctx, req, onChunk)
}

func TestChatReceivesOriginalAttachmentsAndSendsVisionOnlyForCurrentTurn(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/qS0AAAAASUVORK5CYII=")
	require.NoError(t, err)
	voice := []byte("OggS original voice fixture")
	recognizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/audio/transcriptions" || req.Header.Get("Authorization") != "Bearer local-test" ||
			req.FormValue("model") != "local-stt" {
			t.Error("unexpected speech-to-text request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.MultipartForm != nil {
			defer req.MultipartForm.RemoveAll()
		}
		file, _, err := req.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(voice, data) {
			t.Error("voice bytes changed before transcription")
		}
		_, _ = io.WriteString(w, `{"text":"متن ویس آزمایشی"}`)
	}))
	defer recognizer.Close()

	model := &attachmentModel{mockLLMClient: mockLLMClient{reply: "Received."}, requests: make(chan llm.ChatRequest, 2)}
	ag, router, cleanup := setupTestAgent(t, model)
	defer cleanup()
	env := &envs.Env{
		WorkspaceDir: t.TempDir(), RouterBaseURL: "http://model.invalid", RouterAPIKey: "test",
		STTBaseURL: recognizer.URL + "/v1", STTModel: "local-stt", STTAPIKey: "local-test",
	}
	handlers.NewWebHandler(ag, nil, nil, nil, env, logger.NewDefault()).RegisterRoutes(router)

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	require.NoError(t, form.WriteField("session_id", "media"))
	for _, item := range []struct {
		name string
		data []byte
	}{{"image.png", png}, {"voice.ogg", voice}, {"notes.txt", []byte("plain text fixture")}} {
		file, err := form.CreateFormFile("attachments", item.name)
		require.NoError(t, err)
		_, err = file.Write(item.data)
		require.NoError(t, err)
	}
	require.NoError(t, form.Close())
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Received.")

	first := <-model.requests
	current := first.Messages[len(first.Messages)-1]
	require.Contains(t, current.Content, "متن ویس آزمایشی")
	require.Contains(t, current.Content, "[Current voice transcribed successfully]")
	require.Contains(t, current.Content, "plain text fixture")
	require.Len(t, current.ImageURLs, 1)
	wire, err := json.Marshal(current)
	require.NoError(t, err)
	require.Contains(t, string(wire), `"type":"image_url"`)
	require.Contains(t, string(wire), "data:image/png;base64,"+base64.StdEncoding.EncodeToString(png))

	history, err := ag.GetSessionStore().GetHistory(context.Background(), "media", 20)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(history), 2)
	require.Len(t, history[0].Attachments, 3)
	require.Equal(t, "متن ویس آزمایشی", history[0].Content)
	for i, want := range [][]byte{png, voice, []byte("plain text fixture")} {
		item := history[0].Attachments[i]
		require.Contains(t, current.Content, item.Path)
		data, err := os.ReadFile(filepath.Join(env.WorkspaceDir, item.Path))
		require.NoError(t, err)
		require.Equal(t, want, data)
		download := httptest.NewRecorder()
		router.ServeHTTP(download, httptest.NewRequest(http.MethodGet, "/chat/file?path="+url.QueryEscape(item.Path), nil))
		require.Equal(t, http.StatusOK, download.Code)
		require.Equal(t, want, download.Body.Bytes())
	}

	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/chat?session_id=media", nil))
	require.Contains(t, page.Body.String(), "chat-user-attachment")
	require.Contains(t, page.Body.String(), "voice.ogg")

	req = httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", strings.NewReader("session_id=media&message=followup"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	next := <-model.requests
	var content strings.Builder
	for _, message := range next.Messages {
		require.Empty(t, message.ImageURLs)
		content.WriteString(message.Content)
	}
	require.Contains(t, content.String(), history[0].Attachments[0].Path)
	require.NotContains(t, content.String(), "plain text fixture")
}

func TestChatUploadUsesConfiguredAggregateLimitAndCleansUpPartialBatch(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	workspace := t.TempDir()
	env := &envs.Env{
		WorkspaceDir: workspace, RouterBaseURL: "http://model.invalid", RouterAPIKey: "test", WebUploadMaxMiB: 2,
	}
	handlers.NewWebHandler(ag, nil, nil, nil, env, logger.NewDefault()).RegisterRoutes(router)
	var payload bytes.Buffer
	form := multipart.NewWriter(&payload)
	for _, name := range []string{"first.bin", "second.bin"} {
		part, err := form.CreateFormFile("attachments", name)
		require.NoError(t, err)
		_, err = part.Write(bytes.Repeat([]byte("a"), (1<<20)+1))
		require.NoError(t, err)
	}
	require.NoError(t, form.Close())
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", &payload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	require.Contains(t, w.Body.String(), "2 MiB")
	require.NoError(t, filepath.WalkDir(workspace, func(path string, entry os.DirEntry, err error) error {
		if err == nil {
			require.True(t, entry.IsDir(), "unexpected partial file: %s", path)
		}
		return err
	}))
}

func TestChatVoiceUsesSettingsAndNeverForwardsKeyToAnotherConnection(t *testing.T) {
	type transcriptionRequest struct{ path, key, model string }
	requests := make(chan transcriptionRequest, 2)
	recognize := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests <- transcriptionRequest{req.URL.Path, req.Header.Get("Authorization"), req.FormValue("model")}
		switch req.FormValue("model") {
		case "silent-model":
			_, _ = io.WriteString(w, `{"text":" "}`)
			return
		case "unavailable-model":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"text":"متن ویس"}`)
	})
	chatProvider := httptest.NewServer(recognize)
	defer chatProvider.Close()
	voiceProvider := httptest.NewServer(recognize)
	defer voiceProvider.Close()

	model := &attachmentModel{mockLLMClient: mockLLMClient{reply: "Received."}, requests: make(chan llm.ChatRequest, 3)}
	ag, router, cleanup := setupTestAgent(t, model)
	defer cleanup()
	env := &envs.Env{WorkspaceDir: t.TempDir(), RouterBaseURL: chatProvider.URL + "/v1", RouterAPIKey: "chat-key"}
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, env)
	require.NoError(t, err)
	handlers.NewWebHandler(ag, nil, nil, store, env, logger.NewDefault()).RegisterRoutes(router)

	save := func(endpoint, sttModel, enabled string) *httptest.ResponseRecorder {
		values := url.Values{
			"router_base_url": {env.RouterBaseURL}, "stt_enabled": {enabled},
			"stt_base_url": {endpoint}, "stt_model": {sttModel},
		}
		req := httptest.NewRequest(http.MethodPost, "/settings/save", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}
	send := func() string {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		require.NoError(t, form.WriteField("session_id", "voice-settings"))
		voice, err := form.CreateFormFile("attachments", "voice.ogg")
		require.NoError(t, err)
		_, err = io.WriteString(voice, "OggS voice fixture")
		require.NoError(t, err)
		require.NoError(t, form.Close())
		req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		return out.Body.String()
	}
	currentModelMessage := func() string {
		t.Helper()
		select {
		case result := <-model.requests:
			return result.Messages[len(result.Messages)-1].Content
		default:
			t.Fatal("chat model did not receive the voice message")
			return ""
		}
	}
	verifyWire := func(want transcriptionRequest) {
		t.Helper()
		select {
		case request := <-requests:
			require.Equal(t, want, request)
		default:
			t.Fatal("transcriber did not receive the voice")
		}
	}
	require.Equal(t, http.StatusBadRequest, save("", "", "true").Code)
	require.False(t, store.Get().STTEnabled)
	require.NoError(t, ag.GetSessionStore().AddMessage(t.Context(), "voice-settings", llm.Message{
		Role: llm.RoleUser, Content: "Previous voice attachment",
	}))
	require.NoError(t, ag.GetSessionStore().AddMessage(t.Context(), "voice-settings", llm.Message{
		Role: llm.RoleAssistant, Content: "Transcription failed with HTTP 503. Please type the message.",
	}))
	require.Equal(t, http.StatusOK, save("", "speech-model", "true").Code)
	send()
	current := currentModelMessage()
	require.Contains(t, current, "متن ویس")
	require.Contains(t, current, "[Current voice transcribed successfully]")
	require.NotContains(t, current, "Transcription failed")
	verifyWire(transcriptionRequest{"/v1/audio/transcriptions", "Bearer chat-key", "speech-model"})
	modelHistory, err := ag.GetSessionStore().GetModelHistory(t.Context(), "voice-settings", 20)
	require.NoError(t, err)
	require.Contains(t, modelHistory[2].Content, "[Current voice transcribed successfully]")

	require.Equal(t, http.StatusOK, save(voiceProvider.URL+"/isolated/v1", "other-model", "true").Code)
	send()
	require.Contains(t, currentModelMessage(), "متن ویس")
	verifyWire(transcriptionRequest{"/isolated/v1/audio/transcriptions", "", "other-model"})

	for _, sttModel := range []string{"silent-model", "unavailable-model"} {
		require.Equal(t, http.StatusOK, save("", sttModel, "true").Code)
		require.Contains(t, send(), "no transcript was available")
		require.Empty(t, model.requests)
		verifyWire(transcriptionRequest{"/v1/audio/transcriptions", "Bearer chat-key", sttModel})
	}

	require.Equal(t, http.StatusOK, save("", "", "false").Code)
	require.Contains(t, send(), "no transcript was available")
	require.Empty(t, model.requests)
	require.Empty(t, requests)
}
