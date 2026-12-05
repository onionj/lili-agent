package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

type approvalModel struct {
	allowFollowup <-chan struct{}
	filePath      string
}

func (approvalModel) ListModels(context.Context) ([]string, error) { return nil, nil }

func (m approvalModel) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	if len(req.Tools) > 0 {
		return m.ChatStream(ctx, req, nil)
	}
	return telegramModelResponse("Fixture title"), nil
}

func (m approvalModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	last := req.Messages[len(req.Messages)-1]
	if last.Role == llm.RoleTool {
		return telegramModelResponse("Fixture turn finished"), nil
	}
	if m.allowFollowup != nil && strings.Contains(last.Content, "The operator approved") {
		select {
		case <-m.allowFollowup:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	function := llm.ToolCallFunction{Name: "run_code", Arguments: `{"language":"bash","code":"printf reboot >> marker"}`}
	if m.filePath != "" {
		args, err := json.Marshal(map[string]string{"action": "delete", "path": m.filePath})
		if err != nil {
			return nil, err
		}
		function = llm.ToolCallFunction{Name: "file_ops", Arguments: string(args)}
	}
	msg := llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
		ID: "fixture", Type: "function", Function: function,
	}}}
	return &llm.ChatResponse{Choices: []llm.Choice{{Message: msg}}}, nil
}

func TestTelegramExternalFileDeletionFollowsSafetySetting(t *testing.T) {
	for _, scenario := range []struct {
		name, expected string
		button         int
		safetyEnabled  bool
	}{
		{"approve", "The approved path was deleted.", 0, true},
		{"reject", "File deletion rejected.", 1, true},
		{"disabled", "Fixture turn finished", 0, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bot, replies, _ := testBot(t)
			db, err := sql.Open("sqlite", ":memory:")
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			db.SetMaxOpenConns(1)
			sessions, err := agent.NewSessionStore(db)
			require.NoError(t, err)
			memories, err := tools.NewMemoryManager(db)
			require.NoError(t, err)
			external := filepath.Join(t.TempDir(), "external.txt")
			require.NoError(t, os.WriteFile(external, []byte("fixture"), 0600))
			mgr := safety.NewManager(scenario.safetyEnabled)
			registry := tools.NewRegistry()
			registry.Register(tools.NewHostFileOpsTool(t.TempDir(), mgr))
			bot.agent = agent.NewAgent(approvalModel{filePath: external}, registry, prompt.NewManager(""), memories, sessions, bot.logger)
			bot.SetSafetyManager(mgr)
			bot.SetAllowedUsers([]string{"42"})

			msg := &Message{MessageID: 123, From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup", IsForum: true},
				MessageThreadID: 77, IsTopicMessage: true, Text: "Delete the fixture"}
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
			if !scenario.safetyEnabled {
				reply := next(func(r sendMessagePayload) bool { return r.ReplyMarkup != nil || r.Text == scenario.expected })
				require.Equal(t, scenario.expected, reply.Text)
				require.Nil(t, reply.ReplyMarkup)
				require.Equal(t, msg.MessageThreadID, reply.MessageThreadID)
				require.NoFileExists(t, external)
				require.Empty(t, mgr.ListPending())
				return
			}
			buttons := next(func(r sendMessagePayload) bool { return r.ReplyMarkup != nil })
			require.Equal(t, msg.MessageThreadID, buttons.MessageThreadID)
			require.Contains(t, buttons.Text, external)
			require.Contains(t, buttons.Text, "2 minutes")
			next(func(r sendMessagePayload) bool { return r.Text == "Fixture turn finished" })
			require.FileExists(t, external)
			data := buttons.ReplyMarkup.InlineKeyboard[0][scenario.button].CallbackData
			bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: &User{ID: 77}, Message: msg, Data: data})
			require.Len(t, mgr.ListPending(), 1)
			bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: msg.From, Message: msg, Data: data})
			reply := next(func(r sendMessagePayload) bool { return r.Text == scenario.expected })
			require.Equal(t, msg.MessageThreadID, reply.MessageThreadID)
			if scenario.button == 0 {
				require.NoFileExists(t, external)
			} else {
				require.FileExists(t, external)
			}
			require.Empty(t, mgr.ListPending())
		})
	}
}

func TestTelegramApprovalButtonResumesExactCommand(t *testing.T) {
	bot, replies, requests := testBot(t)
	allowFollowup := make(chan struct{})
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	releaseFollowup := sync.OnceFunc(func() { close(allowFollowup) })
	defer releaseFollowup()
	db.SetMaxOpenConns(1)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	registry := tools.NewRegistry()
	dir := t.TempDir()
	mgr := safety.NewManager(true)
	registry.Register(tools.NewCodeRunnerTool(dir, time.Second, mgr))
	bot.agent = agent.NewAgent(approvalModel{allowFollowup: allowFollowup}, registry, prompt.NewManager(""), memories, sessions, bot.logger)
	bot.SetSafetyManager(mgr)
	bot.SetAllowedUsers([]string{"42"})

	msg := &Message{MessageID: 123, From: &User{ID: 42}, Chat: Chat{ID: 42, Type: "private"}, Text: "Run fixture"}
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
	require.Contains(t, buttons.Text, "2 minutes")
	waitDone := func(r sendMessagePayload) bool { return r.Text == "Fixture turn finished" }
	next(waitDone)
	require.NoFileExists(t, filepath.Join(dir, "marker"))
	data := buttons.ReplyMarkup.InlineKeyboard[0][0].CallbackData
	bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: &User{ID: 77}, Message: msg, Data: data})
	require.Len(t, mgr.ListPending(), 1)
	bot.handleCallbackQuery(&CallbackQuery{ID: "fixture", From: msg.From, Message: msg, Data: data})
	timeout := time.After(2 * time.Second)
	edited := false
waitForTyping:
	for {
		select {
		case path := <-requests:
			if edited && path == "/sendChatAction" {
				break waitForTyping
			}
			edited = edited || path == "/editMessageText"
			// The original turn also edits its progress message before the callback.
			if path == "/answerCallbackQuery" {
				edited = false
			}
		case <-timeout:
			t.Fatal("approval follow-up did not send Telegram typing")
		}
	}
	releaseFollowup()
	next(waitDone)
	require.FileExists(t, filepath.Join(dir, "marker"))
	require.Empty(t, mgr.ListPending())
}

func TestSafetyReplyUsesCurrentPanelLanguage(t *testing.T) {
	bot, replies, _ := testBot(t)
	bot.SetAllowedUsers([]string{"42"})
	for _, tc := range []struct{ lang, want string }{
		{"en", "Command approvals are unavailable on this server."},
		{"fa", "سیستم ایمنی در این سرور فعال نشده است."},
	} {
		bot.agent.UpdateConfig(agent.AgentConfig{DefaultLanguage: tc.lang})
		bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: 42, Type: "private"}, Text: "/safety"})
		select {
		case reply := <-replies:
			require.Contains(t, reply.Text, tc.want)
		case <-time.After(3 * time.Second):
			t.Fatal("missing /safety reply")
		}
	}
}
