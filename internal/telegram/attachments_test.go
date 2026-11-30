package telegram

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestTelegramIncomingVoiceReachesConversationWithOriginal(t *testing.T) {
	const voice = "OggS Telegram voice fixture"
	const session = "tg:42"
	fetched := make(chan string, 3)
	replied := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/bot101:fixture/getFile":
			fetched <- req.URL.Query().Get("file_id")
			_, _ = io.WriteString(w, `{"ok":true,"result":{"file_path":"voice/note.ogg"}}`)
		case "/file/bot101:fixture/voice/note.ogg":
			_, _ = io.WriteString(w, voice)
		case "/v1/audio/transcriptions":
			if req.FormValue("model") != "speech-model" || req.Header.Get("Authorization") != "Bearer current-key" {
				t.Error("unexpected live speech-to-text settings")
			}
			if req.MultipartForm != nil {
				defer req.MultipartForm.RemoveAll()
			}
			_, _ = io.WriteString(w, `{"text":"Telegram voice transcript"}`)
		case "/bot101:fixture/sendMessage":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
			replied <- struct{}{}
		case "/bot101:fixture/sendChatAction":
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	log := logger.NewDefault()
	bot, err := NewBot("101:fixture", nil, log)
	require.NoError(t, err)
	defer bot.Stop()
	bot.apiBaseURL, bot.httpClient = server.URL+"/bot101:fixture", server.Client()
	bot.SetAllowedUsers([]string{"42"})
	bot.SetWorkspaceDir(t.TempDir())
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	bot.SetTranscriber(func() attachments.Transcriber { return store.Get().Transcriber() })
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	model := &steeringModel{followup: make(chan llm.ChatRequest, 1)}
	bot.agent = agent.NewAgent(model, tools.NewRegistry(), prompt.NewManager(""), memories, sessions, log)
	msg := func(sender int64) *Message {
		return &Message{
			From: &User{ID: sender}, Chat: Chat{ID: 42, Type: "private"},
			Voice: &incomingFile{ID: fmt.Sprint(sender)}, Caption: "",
		}
	}
	bot.handleMessage(msg(84))
	bot.handleMessage(msg(42))
	select {
	case request := <-model.followup:
		require.Contains(t, request.Messages[len(request.Messages)-1].Content, "Speech-to-text unavailable")
	case <-time.After(3 * time.Second):
		t.Fatal("voice message did not reach the model")
	}
	select {
	case <-replied:
	case <-time.After(3 * time.Second):
		t.Fatal("voice reply was not delivered")
	}
	require.Equal(t, "42", <-fetched)
	require.Empty(t, fetched)
	history, err := sessions.GetHistory(context.Background(), session, 20)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	require.Len(t, history[0].Attachments, 1)
	saved, err := os.ReadFile(filepath.Join(bot.workspaceDir, history[0].Attachments[0].Path))
	require.NoError(t, err)
	require.Equal(t, voice, string(saved))
	st := store.Get()
	st.RouterBaseURL = server.URL + "/v1"
	st.RouterAPIKey = "current-key"
	st.STTEnabled = true
	st.STTModel = "speech-model"
	require.NoError(t, store.Update(t.Context(), st))
	bot.handleMessage(msg(42))
	select {
	case request := <-model.followup:
		require.Contains(t, request.Messages[len(request.Messages)-1].Content, "Telegram voice transcript")
	case <-time.After(3 * time.Second):
		t.Fatal("transcribed voice did not reach the model")
	}
	select {
	case <-replied:
	case <-time.After(3 * time.Second):
		t.Fatal("transcribed voice reply was not delivered")
	}
}
