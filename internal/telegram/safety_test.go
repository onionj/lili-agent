package telegram

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

type approvalModel struct{}

func (approvalModel) ListModels(context.Context) ([]string, error) { return nil, nil }

func (m approvalModel) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	if len(req.Tools) > 0 {
		return m.ChatStream(ctx, req, nil)
	}
	return telegramModelResponse("Fixture title"), nil
}

func (approvalModel) ChatStream(_ context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	last := req.Messages[len(req.Messages)-1]
	if last.Role == llm.RoleTool {
		return telegramModelResponse("Fixture turn finished"), nil
	}
	msg := llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
		ID: "fixture", Type: "function", Function: llm.ToolCallFunction{
			Name: "run_code", Arguments: `{"language":"bash","code":"printf reboot >> marker"}`,
		},
	}}}
	return &llm.ChatResponse{Choices: []llm.Choice{{Message: msg}}}, nil
}

func TestTelegramApprovalButtonResumesExactCommand(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	registry := tools.NewRegistry()
	dir := t.TempDir()
	mgr := safety.NewManager(true)
	registry.Register(tools.NewCodeRunnerTool(dir, time.Second, mgr))
	bot.agent = agent.NewAgent(approvalModel{}, registry, prompt.NewManager(""), memories, sessions, bot.logger)
	bot.SetSafetyManager(mgr)
	bot.SetAllowedUsers([]string{"42"})

	msg := &Message{From: &User{ID: 42}, Chat: Chat{ID: 42, Type: "private"}, Text: "Run fixture"}
	bot.handleMessage(msg)
	next := func(match func(sendMessagePayload) bool) sendMessagePayload {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case reply := <-replies:
				if match(reply) {
					return reply
				}
			case <-timeout:
				t.Fatal("timed out waiting for Telegram reply")
			}
		}
	}
	buttons := next(func(r sendMessagePayload) bool { return r.ReplyMarkup != nil })
	require.Contains(t, buttons.Text, "printf reboot &gt;&gt; marker")
	require.Contains(t, buttons.Text, "2 دقیقه")
	waitDone := func(r sendMessagePayload) bool { return r.Text == "Fixture turn finished" }
	next(waitDone)
	require.NoFileExists(t, filepath.Join(dir, "marker"))
	data := buttons.ReplyMarkup.InlineKeyboard[0][0].CallbackData
	bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: &User{ID: 77}, Message: msg, Data: data})
	require.Len(t, mgr.ListPending(), 1)
	bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: msg.From, Message: msg, Data: data})
	next(waitDone)
	require.FileExists(t, filepath.Join(dir, "marker"))
	require.Empty(t, mgr.ListPending())
}
