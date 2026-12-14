package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/browser/browsertest"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

type browserJourneyModel struct{ sharedSessionsModel }

func (browserJourneyModel) ChatStream(_ context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	var results int
	for _, msg := range req.Messages {
		if msg.Role == llm.RoleTool {
			results++
		}
	}
	actions := []string{`{"action":"open","url":"https://events.example"}`, `{"action":"handoff"}`, `{"action":"read"}`}
	if results >= len(actions) {
		return telegramModelResponse("Your seminar begins at 11 AM"), nil
	}
	resp := telegramModelResponse("")
	resp.Choices[0].Message.ToolCalls = []llm.ToolCall{{ID: "browser-" + string(rune('a'+results)), Type: "function", Function: llm.ToolCallFunction{Name: "browser", Arguments: actions[results]}}}
	return resp, nil
}

func TestBrowserHandoffFromTelegramReturnsToSameTopic(t *testing.T) {
	bot, replies, _ := testBot(t)
	const chatID = "tg:-123:topic:77"
	var resumed atomic.Bool
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := browser.State{BrowserID: "ephemeral", Generation: "1", State: "agent"}
		if r.URL.Path == "/state" {
			require.Equal(t, chatID, r.URL.Query().Get("session"))
			if resumed.Load() {
				state.Generation = "3"
			} else {
				state.State = "human"
				state.Generation = "2"
			}
			json.NewEncoder(w).Encode(state)
			return
		}
		var act struct{ Session, Action string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&act))
		require.Equal(t, chatID, act.Session)
		if act.Action == "handoff" {
			state.State = "human"
			state.Generation = "2"
		}
		if act.Action == "read" {
			require.True(t, resumed.Load())
		}
		json.NewEncoder(w).Encode(browser.ActionResult{State: state, Created: act.Action == "open", Text: "Seminar at 11 AM"})
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, "12345678901234567890123456789012", "https://lili.example")
	require.NoError(t, err)
	registry := tools.NewRegistry()
	channels := channel.NewRegistry()
	require.NoError(t, channels.Register(bot))
	registry.Register(tools.NewBrowserTool(client, channels, func() string { return "en" }, t.TempDir()))
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	bot.agent = agent.NewAgent(browserJourneyModel{}, registry, prompt.NewManager(""), memories, sessions, bot.logger)
	defer bot.agent.CancelSession(chatID)
	bot.SetAllowedUsers([]string{"42"})
	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup", IsForum: true}, MessageThreadID: 77, IsTopicMessage: true, Text: "Check my seminar time"})
	seen := []string{}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case msg := <-replies:
			require.Equal(t, int64(-123), msg.ChatID)
			require.Equal(t, 77, msg.MessageThreadID)
			switch {
			case strings.Contains(msg.Text, "Watch the browser"):
				require.Contains(t, msg.Text, "https://lili.example/browser?session_id=tg%3A-123%3Atopic%3A77")
				seen = append(seen, "watch")
			case strings.Contains(msg.Text, "browser is waiting"):
				require.Contains(t, msg.Text, "https://lili.example/browser?session_id=tg%3A-123%3Atopic%3A77")
				seen = append(seen, "handoff")
				resumed.Store(true)
			case strings.Contains(msg.Text, "seminar begins"):
				require.Equal(t, []string{"watch", "handoff"}, seen)
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for browser journey; saw %v", seen)
		}
	}
}
