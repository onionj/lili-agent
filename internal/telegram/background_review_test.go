package telegram

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/prompts"
	"github.com/stretchr/testify/require"
)

type telegramReviewModel struct {
	llm.Client
}

func (telegramReviewModel) Chat(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	for _, msg := range req.Messages {
		if strings.HasPrefix(msg.Content, strings.TrimSpace(prompts.BackgroundReview)) {
			return telegramModelResponse(`{"facts":[{"text":"User prefers UTC for all reports.","evidence":"use UTC for all my reports"}]}`), nil
		}
	}
	return telegramModelResponse("Report ready."), nil
}

func (m telegramReviewModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func TestTelegramBackgroundReviewFollowsReplyInSameTopic(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	require.NoError(t, sessions.SetSessionTitle(t.Context(), "tg:-123:topic:77", "Review fixture"))
	bot.agent = agent.NewAgent(telegramReviewModel{}, tools.NewRegistry(), prompt.NewManager(""), memories, sessions, bot.logger)
	bot.agent.EnableBackgroundReview(1, func(ctx context.Context, text string) error {
		_, chatID, threadID := scheduler.DestinationFromContext(ctx)
		return bot.SendMessageContext(ctx, chatID, threadID, text)
	})
	defer bot.agent.StopBackgroundReview()
	bot.SetAllowedUsers([]string{"42"})
	bot.handleMessage(&Message{
		From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup", IsForum: true},
		MessageThreadID: 77, IsTopicMessage: true, Text: "Please use UTC for all my reports.",
	})
	for _, want := range []string{"Report ready.", "Self-improvement review"} {
		select {
		case reply := <-replies:
			require.Equal(t, int64(-123), reply.ChatID)
			require.Equal(t, 77, reply.MessageThreadID)
			require.Contains(t, reply.Text, want)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for %q", want)
		}
	}
}
