//go:build liveeval

package telegram

import (
	"context"
	"database/sql"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Use the real model with an isolated Telegram Bot API recipient.
func TestLiveRouterTelegramTopic(t *testing.T) {
	if os.Getenv("LILI_TEST_LIVE_ROUTER") != "1" {
		t.Skip("requires a live router")
	}
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "telegram.db"))
	require.NoError(t, err)
	defer db.Close()
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	local := envs.NewEnv()
	model := llm.NewRouterClient(local.RouterBaseURL, local.RouterAPIKey, local.RouterModel, nil)
	bot.agent = agent.NewAgent(model, tools.NewRegistry(), prompt.NewManager(""), memories, sessions, bot.logger)
	bot.SetAllowedUsers([]string{"42"})
	const id = "tg:-123:topic:77"
	require.NoError(t, sessions.SetSessionTitle(context.Background(), id, "test"))
	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"}, IsTopicMessage: true, MessageThreadID: 77, Text: "Reply with only the word PEBBLE."})
	deadline := time.After(90 * time.Second)
	for {
		select {
		case got := <-replies:
			require.Equal(t, int64(-123), got.ChatID)
			require.Equal(t, 77, got.MessageThreadID)
			if strings.Contains(strings.ToUpper(got.Text), "PEBBLE") {
				return
			}
		case <-deadline:
			t.Fatal("no model reply in original Telegram topic")
		}
	}
}
