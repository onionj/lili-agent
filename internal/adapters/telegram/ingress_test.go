package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func testBot(t *testing.T) (*Bot, <-chan sendMessagePayload, <-chan string) {
	t.Helper()
	replies := make(chan sendMessagePayload, 20)
	requests := make(chan string, 20)
	// Telegram routes edits by the original chat/message pair.
	var topics sync.Map
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		if r.URL.Path == "/sendMessage" || r.URL.Path == "/editMessageText" {
			var request struct {
				sendMessagePayload
				MessageID int `json:"message_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode Telegram reply: %v", err)
			}
			if r.URL.Path == "/editMessageText" {
				if topic, ok := topics.Load([2]int64{request.ChatID, int64(request.MessageID)}); ok {
					request.MessageThreadID = topic.(int)
				} else {
					http.Error(w, "unknown message", http.StatusBadRequest)
					return
				}
			} else {
				topics.Store([2]int64{request.ChatID, 123}, request.MessageThreadID)
			}
			replies <- request.sendMessagePayload
		}
		if r.URL.Path == "/sendChatAction" {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
		} else {
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":123}}`)
		}
	}))
	t.Cleanup(api.Close)
	return &Bot{agent: &agent.Agent{}, apiBaseURL: api.URL, httpClient: api.Client(), logger: logger.NewDefault()}, replies, requests
}

func TestUnauthorizedTelegramSenderIsIgnored(t *testing.T) {
	bot, _, requests := testBot(t)
	bot.SetAllowedUsers([]string{"42"})
	bot.handleMessage(&Message{From: &User{ID: 84}, Chat: Chat{ID: -123, Type: "supergroup"}, Text: "/help"})
	bot.handleCallbackQuery(&CallbackQuery{ID: "callback", From: &User{ID: 84}})
	select {
	case path := <-requests:
		t.Fatalf("unexpected Telegram request from unauthorized update: %s", path)
	default:
	}
}

type sharedSessionsModel struct{}

func (sharedSessionsModel) ListModels(context.Context) ([]string, error) { return nil, nil }
func (sharedSessionsModel) Chat(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
	return telegramModelResponse("Fixture title"), nil
}
func (sharedSessionsModel) ChatStream(_ context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		var results []string
		for _, msg := range req.Messages {
			if msg.Role == llm.RoleTool {
				results = append(results, msg.Content)
			}
		}
		return telegramModelResponse("Shared results\n" + strings.Join(results, "\n")), nil
	}
	resp := telegramModelResponse("")
	resp.Choices[0].Message.ToolCalls = []llm.ToolCall{
		{ID: "shared-history", Type: "function", Function: llm.ToolCallFunction{Name: "session_history", Arguments: `{"action":"read","session_id":"chat-shared-fixture"}`}},
		{ID: "shared-schedule", Type: "function", Function: llm.ToolCallFunction{Name: "schedule_task", Arguments: `{"action":"pause","name":"shared-reminder"}`}},
	}
	return resp, nil
}

func TestAllowedTelegramTopicCanReadAndManageOtherSessions(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	store, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	const origin = "chat-shared-fixture"
	const fixture = "A report about growing basil"
	require.NoError(t, store.AddMessage(ctx, origin, llm.Message{Role: llm.RoleUser, Content: fixture}))
	manager := scheduler.NewManager(db)
	runAt := time.Now().Add(time.Hour)
	_, err = manager.Create(ctx, scheduler.Job{SessionID: origin, Name: "shared-reminder", TaskPrompt: "Water the basil", Mode: scheduler.ModeReminder, RunAt: &runAt})
	require.NoError(t, err)
	registry := tools.NewRegistry()
	registry.Register(tools.NewSessionHistoryTool(store))
	registry.Register(tools.NewScheduleTool(manager))
	bot.agent = agent.NewAgent(sharedSessionsModel{}, registry, prompt.NewManager(""), memories, store, bot.logger)
	bot.SetAllowedUsers([]string{"42"})
	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"}, IsTopicMessage: true, MessageThreadID: 77, Text: "Read the other chat and pause its reminder"})
	timeout := time.After(5 * time.Second)
waitForAnswer:
	for {
		select {
		case reply := <-replies:
			if strings.Contains(reply.Text, "Shared results") {
				require.Equal(t, 77, reply.MessageThreadID)
				require.Contains(t, reply.Text, fixture)
				break waitForAnswer
			}
		case <-timeout:
			t.Fatal("no final reply in the Telegram topic")
		}
	}
	jobs, err := manager.ListInSession(ctx, origin)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, "paused", jobs[0].Status)
}

func TestForeignBotCommandIsIgnored(t *testing.T) {
	bot, _, requests := testBot(t)
	bot.SetAllowedUsers([]string{"42"})
	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"}, Text: "/help@another_bot"})
	select {
	case path := <-requests:
		t.Fatalf("unexpected response to command addressed to another bot: %s", path)
	default:
	}
}

func TestTelegramRefreshMemoryTargetsTheOriginatingTopic(t *testing.T) {
	bot, err := NewBot("101:fixture", "", nil, logger.NewDefault())
	require.NoError(t, err)
	defer bot.Stop()
	replies := make(chan sendMessagePayload, 1)
	bot.httpClient = &http.Client{Transport: startupTransport(func(req *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(req.URL.Path, "/sendMessage") {
			return nil, fmt.Errorf("unexpected request path: %s", req.URL.Path)
		}
		var payload sendMessagePayload
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		replies <- payload
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":123}}`))}, nil
	})}
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	mem, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	bot.agent = agent.NewAgent(nil, nil, nil, mem, sessions, bot.logger)
	bot.SetAllowedUsers([]string{"42"})
	bot.username = "lili_bot"
	ctx := context.Background()
	pin, err := mem.SaveNew(ctx, "Old fixture preference")
	require.NoError(t, err)
	require.NoError(t, mem.SetPinned(ctx, pin.ID, true))
	for _, topic := range []int{7, 8} {
		_, err := mem.FreezeSessionFacts(ctx, telegramSessionID(-123, topic))
		require.NoError(t, err)
	}
	require.NoError(t, mem.Update(ctx, pin.ID, "Updated fixture preference"))

	bot.handleMessage(&Message{
		From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"}, Text: "/refresh_memory@lili_bot",
		IsTopicMessage: true, MessageThreadID: 7,
	})
	select {
	case reply := <-replies:
		require.Equal(t, 7, reply.MessageThreadID)
		require.Contains(t, reply.Text, "Pinned memory refreshed for this chat")
	case <-time.After(3 * time.Second):
		t.Fatal("expected a reply in the originating Telegram topic")
	}
	selected, err := mem.FrozenSessionFacts(ctx, telegramSessionID(-123, 7))
	require.NoError(t, err)
	require.Equal(t, []string{"Updated fixture preference"}, selected)
	other, err := mem.FrozenSessionFacts(ctx, telegramSessionID(-123, 8))
	require.NoError(t, err)
	require.Equal(t, []string{"Old fixture preference"}, other)
}

func TestTelegramClearReportsStorageFailure(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	bot.agent = agent.NewAgent(nil, nil, nil, nil, sessions, bot.logger)
	bot.SetAllowedUsers([]string{"42"})

	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: 42, Type: "private"}, Text: "/clear"})
	select {
	case reply := <-replies:
		require.Contains(t, reply.Text, "Could not clear the conversation")
	case <-time.After(3 * time.Second):
		t.Fatal("expected a reply when storage is unavailable")
	}
}

func TestTelegramQuestionMarkRepliesWithoutInterrupting(t *testing.T) {
	for _, tc := range []struct {
		name, lang, input, want string
		busy                    bool
	}{
		{"English idle", "en", "?", "/help", false},
		{"Persian idle", "fa", "؟", "سؤالت رو بفرست", false},
		{"Persian busy", "fa", " ؟ ", "هنوز دارم روی پیام قبلی کار می‌کنم", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, replies, requests := testBot(t)
			bot.SetAllowedUsers([]string{"42"})
			bot.agent.UpdateConfig(agent.AgentConfig{DefaultLanguage: tc.lang})
			active, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if tc.busy {
				bot.ingress = &busyReceiver{bot: bot}

			}
			bot.handleMessage(&Message{
				From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"},
				Text: tc.input, IsTopicMessage: true, MessageThreadID: 77,
			})
			select {
			case reply := <-replies:
				require.Contains(t, reply.Text, tc.want)
				require.Equal(t, 77, reply.MessageThreadID)
			case <-time.After(3 * time.Second):
				t.Fatal("expected a direct reply in the same topic")
			}
			require.Equal(t, "/sendMessage", <-requests)
			require.NoError(t, active.Err(), "a status check must not interrupt the active turn")
		})
	}
}

type steeringModel struct {
	started  chan struct{}
	followup chan llm.ChatRequest
}

func (*steeringModel) ListModels(context.Context) ([]string, error) { return nil, nil }

func (*steeringModel) Chat(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
	return telegramModelResponse("Telegram session title"), nil
}

func (m *steeringModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if strings.HasSuffix(req.Messages[len(req.Messages)-1].Content, "Draft an email") {
		close(m.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	m.followup <- req
	return telegramModelResponse("Here is the revised draft"), nil
}

func telegramModelResponse(text string) *llm.ChatResponse {
	return &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: text}}}}
}

func TestFollowupSteersActiveTelegramTurnInSameTopic(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	sessions, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	model := &steeringModel{started: make(chan struct{}), followup: make(chan llm.ChatRequest, 1)}
	bot.agent = agent.NewAgent(model, tools.NewRegistry(), prompt.NewManager(""), memories, sessions, bot.logger)
	bot.SetAllowedUsers([]string{"42"})
	bot.username = "lili_bot"

	var message Message
	require.NoError(t, json.Unmarshal([]byte(`{
		"from":{"id":42},
		"chat":{"id":-123,"type":"supergroup","is_forum":true},
		"message_thread_id":77,
		"is_topic_message":true
	}`), &message))
	first := message
	first.Text = "/ask@lili_bot Draft an email"
	bot.handleMessage(&first)
	select {
	case <-model.started:
	case <-time.After(3 * time.Second):
		t.Fatal("first model turn did not start")
	}
	t.Cleanup(func() { bot.agent.CancelSession("tg:-123:topic:77") })

	message.Text = "Make it shorter"
	bot.handleMessage(&message)
	select {
	case req := <-model.followup:
		var conversation []string
		for _, message := range req.Messages {
			if message.Role == llm.RoleUser || message.Role == llm.RoleAssistant {
				conversation = append(conversation, message.Content)
			}
		}
		require.Len(t, conversation, 3)
		require.True(t, strings.HasSuffix(conversation[0], "Draft an email"))
		require.Contains(t, strings.ToLower(conversation[1]), "follow-up")
		require.Contains(t, conversation[2], "Previous turn interrupted")
		require.True(t, strings.HasSuffix(conversation[2], "Make it shorter"), conversation[2])
	case <-time.After(3 * time.Second):
		t.Fatal("follow-up did not interrupt the first model turn")
	}

	select {
	case reply := <-replies:
		require.Equal(t, int64(-123), reply.ChatID)
		require.Equal(t, 77, reply.MessageThreadID)
		require.Equal(t, "Here is the revised draft", reply.Text)
	case <-time.After(3 * time.Second):
		t.Fatal("no final Telegram reply")
	}
	select {
	case reply := <-replies:
		t.Fatalf("unexpected extra reply: %q", reply.Text)
	default:
	}
}

func TestAuthorizedGroupCommandRoutesReplyToForumTopic(t *testing.T) {
	for _, test := range []struct {
		name      string
		topicData string
		want      int
	}{
		{"forum topic", `"message_thread_id":77,"is_topic_message":true,`, 77},
		{"general topic", `"message_thread_id":1,"is_topic_message":true,`, 0},
		{"ordinary reply", `"message_thread_id":77,`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			bot, replies, _ := testBot(t)
			bot.username = "lili_bot"
			bot.SetAllowedUsers([]string{"42"})
			var msg Message
			require.NoError(t, json.Unmarshal([]byte(`{`+test.topicData+`
				"from":{"id":42,"username":"operator"},
				"chat":{"id":-123,"type":"supergroup"},
				"text":"/help@LILI_BOT"
			}`), &msg))
			bot.handleMessage(&msg)
			select {
			case reply := <-replies:
				require.Equal(t, int64(-123), reply.ChatID)
				require.Equal(t, test.want, reply.MessageThreadID)
				require.Contains(t, reply.Text, "Send me a message, photo, file, or voice note.")
				require.Contains(t, reply.Text, "/ask@lili_bot")
				require.Contains(t, reply.Text, "/remember")
			case <-time.After(3 * time.Second):
				t.Fatal("Lili did not respond to a command from an authorized user")
			}
		})
	}
}

func TestTelegramWorkspaceUploadRejectsEscapeAndSendsRegularFile(t *testing.T) {
	bot, _, requests := testBot(t)
	workspace := t.TempDir()
	bot.SetWorkspaceDir(workspace)
	outside := filepath.Join(t.TempDir(), "private.txt")
	require.NoError(t, os.WriteFile(outside, []byte("private"), 0600))
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "escape.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "report.txt"), []byte("report"), 0600))

	ctx := context.Background()
	require.Error(t, bot.sendWorkspaceFile(ctx, -123, 77, outside, "private"))
	require.Error(t, bot.sendWorkspaceFile(ctx, -123, 77, "escape.txt", "private"))
	select {
	case path := <-requests:
		t.Fatalf("unexpected upload from outside workspace: %s", path)
	default:
	}

	require.NoError(t, bot.sendWorkspaceFile(ctx, -123, 77, "report.txt", "report"))
	select {
	case path := <-requests:
		require.Equal(t, "/sendDocument", path)
	default:
		t.Fatal("regular workspace file was not sent")
	}
}

func TestTelegramReadAcknowledgesOnlyCompletedReplyInItsTopic(t *testing.T) {
	bot, replies, _ := testBot(t)
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	store, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	bot.agent = agent.NewAgent(nil, tools.NewRegistry(), prompt.NewManager(""), nil, store, bot.logger)
	bot.SetAllowedUsers([]string{"42"})

	ctx := context.Background()
	const sessionID = "tg:-123:topic:77"
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: "First answer"}))
	require.NoError(t, store.AddMessage(ctx, "tg:-123:topic:88", llm.Message{Role: llm.RoleAssistant, Content: "Other topic"}))
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: "In progress", ToolCalls: []llm.ToolCall{{ID: "call"}}}))

	bot.handleMessage(&Message{From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup"}, IsTopicMessage: true, MessageThreadID: 77, Text: "/read"})
	select {
	case reply := <-replies:
		require.Equal(t, 77, reply.MessageThreadID)
	case <-time.After(2 * time.Second):
		t.Fatal("missing read acknowledgement")
	}
	check := func(wantRead bool) {
		t.Helper()
		sessions, err := store.ListSessions(ctx)
		require.NoError(t, err)
		for _, session := range sessions {
			if session.ID == sessionID {
				require.NotEmpty(t, session.LastReplyID)
				require.Equal(t, wantRead, session.LastReplyID == session.TelegramRead)
				require.NotEmpty(t, session.TelegramRead)
			} else {
				require.Empty(t, session.TelegramRead)
			}
		}
	}
	check(true)
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: "Second answer"}))
	check(false)
}

type telegramToolModel struct {
	start  chan struct{}
	finish chan struct{}
}

func (*telegramToolModel) ListModels(context.Context) ([]string, error) { return nil, nil }

func (*telegramToolModel) Chat(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
	return telegramModelResponse("Telegram tools"), nil
}

func (m *telegramToolModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		select {
		case <-m.finish:
			return telegramModelResponse("The answer is ready."), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case <-m.start:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &llm.ChatResponse{Choices: []llm.Choice{{
		Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "test-call", Type: "function", Function: llm.ToolCallFunction{
				Name: "save_memory", Arguments: `{"fact":"Telegram integration fixture"}`,
			},
		}}},
	}}}, nil
}

func TestTelegramTypingContinuesWhileBrowserViewsSameSession(t *testing.T) {
	t.Run("named topic", func(t *testing.T) {
		testTelegramTypingWhileBrowserViewsSession(t, 77, 77, "tg:-123:topic:77")
	})
	t.Run("General topic", func(t *testing.T) {
		testTelegramTypingWhileBrowserViewsSession(t, 0, 1, "tg:-123")
	})
}

func testTelegramTypingWhileBrowserViewsSession(t *testing.T, topicID, typingTopicID int, sessionID string) {
	t.Helper()
	bot, replies, requests := testBot(t)
	actions := make(chan sendActionPayload, 10)
	transport := bot.httpClient.Transport
	bot.httpClient.Transport = startupTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/sendChatAction" {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			defer body.Close()
			var action sendActionPayload
			if err := json.NewDecoder(body).Decode(&action); err != nil {
				return nil, err
			}
			actions <- action
		}
		return transport.RoundTrip(req)
	})
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	store, err := agent.NewSessionStore(db)
	require.NoError(t, err)
	memories, err := tools.NewMemoryManager(db)
	require.NoError(t, err)
	registry := tools.NewRegistry()
	registry.Register(tools.NewMemoryTool(memories))
	model := &telegramToolModel{start: make(chan struct{}), finish: make(chan struct{})}
	bot.agent = agent.NewAgent(model, registry, prompt.NewManager(""), memories, store, bot.logger)
	bot.SetAllowedUsers([]string{"42"})
	t.Cleanup(func() { bot.agent.CancelSession(sessionID) })

	router := gin.New()
	handlers.NewWebHandler(bot.agent, nil, nil, nil, nil, bot.logger).RegisterRoutes(router)
	bot.handleMessage(&Message{
		From: &User{ID: 42}, Chat: Chat{ID: -123, Type: "supergroup", IsForum: true},
		IsTopicMessage: topicID != 0, MessageThreadID: topicID, Text: "Remember something",
	})

	expectRequest := func(want string) {
		t.Helper()
		timeout := time.After(2 * time.Second)
		for {
			select {
			case path := <-requests:
				if path == want {
					if want == "/sendChatAction" {
						require.Equal(t, sendActionPayload{ChatID: -123, MessageThreadID: typingTopicID, Action: "typing"}, <-actions)
					}
					return
				}
			case <-timeout:
				t.Fatalf("missing Telegram request %s", want)
			}
		}
	}

	expectRequest("/sendChatAction")
	close(model.start)
	expectRequest("/sendMessage") // Telegram tool progress clears typing.
	for _, page := range []struct {
		id     string
		hidden bool
	}{{sessionID, false}, {"web-default", true}} {
		refreshed := httptest.NewRecorder()
		router.ServeHTTP(refreshed, httptest.NewRequest(http.MethodGet, "/chat?session_id="+page.id, nil))
		require.Equal(t, http.StatusOK, refreshed.Code)
		_, status, found := strings.Cut(refreshed.Body.String(), `id="session-working-status"`)
		require.True(t, found)
		tag, _, _ := strings.Cut(status, ">")
		require.Equal(t, page.hidden, strings.Contains(tag, "hidden"))
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/sync?session_id="+sessionID, nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"running":true`)
	expectRequest("/sendChatAction")
	close(model.finish)
	expectRequest("/sendMessage")
	progress := <-replies
	require.Equal(t, topicID, progress.MessageThreadID)
	require.True(t, progress.DisableNotification)
	select {
	case reply := <-replies:
		require.Equal(t, "The answer is ready.", reply.Text)
		require.Equal(t, topicID, reply.MessageThreadID)
		require.False(t, reply.DisableNotification)
	case <-time.After(2 * time.Second):
		t.Fatal("missing final Telegram reply")
	}
	expectRequest("/deleteMessage")
}

func TestTelegramRequiresValidNumericAllowlist(t *testing.T) {
	bot := &Bot{}
	owner := &User{ID: 42, Username: "operator"}
	require.False(t, bot.isUserAllowed(owner))
	for _, entries := range [][]string{nil, {""}, {"@operator"}, {"operator"}, {"42", "typo"}, {"42", ""}, {"42", "-1"}, {"+42"}, {"0"}} {
		bot.SetAllowedUsers([]string{"42"})
		require.True(t, bot.isUserAllowed(owner))
		bot.SetAllowedUsers(entries)
		require.False(t, bot.isUserAllowed(owner), "entries %v", entries)
	}
	bot.SetAllowedUsers([]string{" 42 ", "7770000000"})
	require.True(t, bot.isUserAllowed(owner))
	require.True(t, bot.isUserAllowed(&User{ID: 7770000000}))
	require.False(t, bot.isUserAllowed(&User{ID: 9, Username: "42"}))
	require.False(t, bot.isUserAllowed(&User{ID: 42, IsBot: true}))
	require.False(t, bot.isUserAllowed(nil))
}

func TestMalformedBotTokenRejectedBeforeConnection(t *testing.T) {
	for _, token := range []string{"fixture", "0:secret", "42:part/path", "42:secret?query", "42:", ":secret"} {
		_, err := NewBot(token, "", nil, logger.NewDefault())
		require.Error(t, err, "invalid token")
	}
}

type busyReceiver struct{ bot *Bot }

func (r *busyReceiver) Submit(in transport.Incoming, view transport.Presenter) {
	cmd := transport.Commands{Agent: r.bot.agent}
	reply := cmd.Hint(transport.CommandRequest{SessionID: in.SessionID, Language: r.bot.agent.GetConfig().DefaultLanguage, Busy: func() bool { return true }})
	view.Reply(context.Background(), reply.Text)
}

func (*busyReceiver) Decide(transport.Incoming, transport.Presenter, string, bool) (*safety.ApprovalRequest, error) {
	panic("unexpected decision")
}
