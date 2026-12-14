package handlers_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebPanel_Endpoints(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()

	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})
	env := &envs.Env{AgentDefaultLanguage: "en", RouterBaseURL: "http://example.test", RouterAPIKey: "fixture"}
	webHandler := handlers.NewWebHandler(ag, nil, nil, nil, env, log)
	webHandler.RegisterRoutes(router)

	// 0. GET / -> directly renders ChatPage (200 OK)
	reqRoot, _ := http.NewRequest(http.MethodGet, "/", nil)
	wRoot := httptest.NewRecorder()
	router.ServeHTTP(wRoot, reqRoot)
	assert.Equal(t, http.StatusOK, wRoot.Code)
	assert.Contains(t, wRoot.Body.String(), "Lili Agent")

	// 1. GET /chat -> 200 OK with HTML content
	reqChat, _ := http.NewRequest(http.MethodGet, "/chat", nil)
	wChat := httptest.NewRecorder()
	router.ServeHTTP(wChat, reqChat)
	assert.Equal(t, http.StatusOK, wChat.Code)
	assert.Contains(t, wChat.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, wChat.Body.String(), "Lili Agent")

	// 3. POST /chat/send
	formData := url.Values{}
	formData.Set("session_id", "web-test-session")
	formData.Set("message", "سلام چطوری؟")
	reqSend, _ := http.NewRequest(http.MethodPost, "/chat/send", strings.NewReader(formData.Encode()))
	reqSend.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wSend := httptest.NewRecorder()
	router.ServeHTTP(wSend, reqSend)
	assert.Equal(t, http.StatusOK, wSend.Code)
	assert.Contains(t, wSend.Body.String(), "chat-bubble")

	// 4. GET /prompt
	reqPrompt, _ := http.NewRequest(http.MethodGet, "/prompt", nil)
	wPrompt := httptest.NewRecorder()
	router.ServeHTTP(wPrompt, reqPrompt)
	assert.Equal(t, http.StatusOK, wPrompt.Code)
	assert.Contains(t, wPrompt.Body.String(), "SOUL.md")

	// 5. GET /tools (English default & Persian ?lang=fa)
	reqTools, _ := http.NewRequest(http.MethodGet, "/tools", nil)
	wTools := httptest.NewRecorder()
	router.ServeHTTP(wTools, reqTools)
	assert.Equal(t, http.StatusOK, wTools.Code)
	assert.Contains(t, wTools.Body.String(), "Active Agent Tools")

	env.AgentDefaultLanguage = "fa"
	reqToolsFa, _ := http.NewRequest(http.MethodGet, "/tools", nil)
	wToolsFa := httptest.NewRecorder()
	router.ServeHTTP(wToolsFa, reqToolsFa)
	assert.Equal(t, http.StatusOK, wToolsFa.Code)
	assert.Contains(t, wToolsFa.Body.String(), "ابزارهای فعال")

	env.AgentDefaultLanguage = "en"
	// 6. GET /memories
	reqMem, _ := http.NewRequest(http.MethodGet, "/memories", nil)
	wMem := httptest.NewRecorder()
	router.ServeHTTP(wMem, reqMem)
	assert.Equal(t, http.StatusOK, wMem.Code)
	assert.Contains(t, wMem.Body.String(), "Memory")

	// 7. GET /schedules
	reqSched, _ := http.NewRequest(http.MethodGet, "/schedules", nil)
	wSched := httptest.NewRecorder()
	router.ServeHTTP(wSched, reqSched)
	assert.Equal(t, http.StatusOK, wSched.Code)
	assert.Contains(t, wSched.Body.String(), "Schedule")

	// 8. GET /tokens
	reqTokens, _ := http.NewRequest(http.MethodGet, "/tokens", nil)
	wTokens := httptest.NewRecorder()
	router.ServeHTTP(wTokens, reqTokens)
	assert.Equal(t, http.StatusOK, wTokens.Code)
	assert.Contains(t, wTokens.Body.String(), "Tokens")

	// 9. GET /settings
	reqSettings, _ := http.NewRequest(http.MethodGet, "/settings", nil)
	wSettings := httptest.NewRecorder()
	router.ServeHTTP(wSettings, reqSettings)
	assert.Equal(t, http.StatusOK, wSettings.Code)
	assert.Contains(t, wSettings.Body.String(), "Settings")

	// 10. GET /static/css/app.css
	reqCSS, _ := http.NewRequest(http.MethodGet, "/static/css/app.css", nil)
	wCSS := httptest.NewRecorder()
	router.ServeHTTP(wCSS, reqCSS)
	assert.Equal(t, http.StatusOK, wCSS.Code)
	assert.Contains(t, wCSS.Body.String(), "--bg-primary")
}

func TestWebNewChatsHaveDistinctSessionIDs(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})
	handlers.NewWebHandler(ag, nil, nil, nil, nil, log).RegisterRoutes(router)

	var previous string
	for range 3 {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/chat/new", nil))
		require.Equal(t, http.StatusSeeOther, response.Code)
		location, err := url.Parse(response.Header().Get("Location"))
		require.NoError(t, err)
		require.Equal(t, "/chat", location.Path)
		sessionID := location.Query().Get("session_id")
		require.NotEmpty(t, sessionID)
		require.NotEqual(t, previous, sessionID)
		previous = sessionID
	}
}

func TestWebNewChatDoesNotInheritDeletedTitle(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)

	const oldID = "chat-deleted-fixture"
	const oldTitle = "Deleted title fixture"
	store := ag.GetSessionStore()
	require.NoError(t, store.CreateSession(t.Context(), oldID, "en"))
	require.NoError(t, store.SetSessionTitle(t.Context(), oldID, oldTitle))

	form := url.Values{"session_id": {oldID}, "from_session": {oldID}}
	request := httptest.NewRequest(http.MethodPost, "/chat/session/delete", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	deleted := httptest.NewRecorder()
	router.ServeHTTP(deleted, request)
	require.Equal(t, http.StatusSeeOther, deleted.Code)

	created := httptest.NewRecorder()
	router.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/chat/new", nil))
	require.Equal(t, http.StatusSeeOther, created.Code)
	location, err := url.Parse(created.Header().Get("Location"))
	require.NoError(t, err)
	id := location.Query().Get("session_id")
	require.NotEmpty(t, id)
	require.NotEqual(t, oldID, id)

	form = url.Values{"session_id": {id}, "message": {"A new and unrelated conversation"}}
	request = httptest.NewRequest(http.MethodPost, "/chat/send", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sent := httptest.NewRecorder()
	router.ServeHTTP(sent, request)
	require.Equal(t, http.StatusOK, sent.Code)
	require.Eventually(t, func() bool {
		title, err := store.GetSessionTitle(t.Context(), id)
		return err == nil && title == "Hello from Lili Agent!"
	}, time.Second, 10*time.Millisecond)

	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, location.String(), nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.NotContains(t, page.Body.String(), oldTitle)
	require.Contains(t, page.Body.String(), "Hello from Lili Agent!")
}

func TestWebClearHistoryControlEncodesSessionID(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})
	handlers.NewWebHandler(ag, nil, nil, nil, nil, log).RegisterRoutes(router)

	const session = "Research & Development"
	require.NoError(t, ag.GetSessionStore().SetSessionTitle(context.Background(), session, "Research"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat?session_id="+url.QueryEscape(session), nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `hx-delete="/chat/clear?session_id=Research+%26+Development"`)
	require.Contains(t, response.Body.String(), `hx-target="#chat-tail"`)
	cleared := httptest.NewRecorder()
	router.ServeHTTP(cleared, httptest.NewRequest(http.MethodDelete, "/chat/clear?session_id="+url.QueryEscape(session), nil))
	require.Equal(t, http.StatusOK, cleared.Code)
	require.Contains(t, cleared.Body.String(), `id="new-messages"`)
	require.Contains(t, cleared.Body.String(), `id="session-working-status"`)

}

func TestWebRefreshMemoryUpdatesOnlyTheSelectedChat(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})
	handlers.NewWebHandler(ag, nil, nil, nil, nil, log).RegisterRoutes(router)
	ctx := context.Background()
	mem := ag.GetMemoryManager()
	pin, err := mem.SaveNew(ctx, "Old fixture preference")
	require.NoError(t, err)
	require.NoError(t, mem.SetPinned(ctx, pin.ID, true))
	for _, id := range []string{"selected", "other"} {
		_, err := mem.FreezeSessionFacts(ctx, id)
		require.NoError(t, err)
	}
	require.NoError(t, mem.Update(ctx, pin.ID, "Updated fixture preference"))

	form := url.Values{"session_id": {"selected"}, "message": {"/refresh_memory"}}
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	stream := httptest.NewRecorder()
	router.ServeHTTP(stream, req)
	require.Equal(t, http.StatusOK, stream.Code)
	require.Contains(t, stream.Body.String(), "event: done")
	require.Contains(t, stream.Body.String(), "Pinned memory refreshed for this chat")
	selected, err := mem.FrozenSessionFacts(ctx, "selected")
	require.NoError(t, err)
	require.Equal(t, []string{"Updated fixture preference"}, selected)
	other, err := mem.FrozenSessionFacts(ctx, "other")
	require.NoError(t, err)
	require.Equal(t, []string{"Old fixture preference"}, other)
	history, err := ag.GetSessionStore().GetModelHistory(ctx, "selected", 10)
	require.NoError(t, err)
	require.Empty(t, history)
}

func TestWebCompactShowsResultAfterReload(t *testing.T) {
	const session = "compact-web-test"
	const summary = "خلاصهٔ گفتگو برای کاربر"
	ag, router, cleanup := setupTestAgent(t, &mockLLMClient{reply: summary})
	defer cleanup()
	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})
	handlers.NewWebHandler(ag, nil, nil, nil, nil, log).RegisterRoutes(router)

	ctx := context.Background()
	store := ag.GetSessionStore()
	for i := 0; i < 3; i++ {
		require.NoError(t, store.AddMessage(ctx, session, llm.Message{Role: llm.RoleUser, Content: "پرسش فارسی کاربر"}))
		require.NoError(t, store.AddMessage(ctx, session, llm.Message{Role: llm.RoleAssistant, Content: "پاسخ فارسی لیلی"}))
	}

	form := url.Values{"session_id": {session}, "message": {"/compact"}}
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1&lang=fa", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	stream := httptest.NewRecorder()
	router.ServeHTTP(stream, req)
	require.Equal(t, http.StatusOK, stream.Code)
	assert.Contains(t, stream.Body.String(), "event: done")
	assert.Contains(t, stream.Body.String(), summary)

	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/chat?session_id="+session, nil))
	require.Equal(t, http.StatusOK, page.Code)
	assert.Equal(t, 1, strings.Count(page.Body.String(), summary))
	assert.Contains(t, page.Body.String(), `class="chat-user-content" dir="auto"`)
	assert.Contains(t, page.Body.String(), `class="chat-message-content" dir="auto"`)

	history, err := store.GetModelHistory(ctx, session, 20)
	require.NoError(t, err)
	require.Len(t, history, 5)
	assert.Equal(t, llm.RoleSystem, history[0].Role)
	assert.Contains(t, history[0].Content, summary)
	for _, message := range history[1:] {
		assert.NotContains(t, message.Content, summary)
		assert.NotEqual(t, "/compact", message.Content)
	}
}

type whiteboardLLM struct {
	mockLLMClient
}

func (m *whiteboardLLM) ChatStream(ctx context.Context, req llm.ChatRequest, onChunk func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		return m.mockLLMClient.ChatStream(ctx, req, onChunk)
	}
	return &llm.ChatResponse{Choices: []llm.Choice{{
		FinishReason: "tool_calls",
		Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "board-call", Type: "function", Function: llm.ToolCallFunction{
				Name:      "whiteboard",
				Arguments: `{"title":"Request flow","format":"diagram","svg_content":"<svg viewBox='0 0 10 10'></svg>"}`,
			},
		}}},
	}}}, nil
}

func TestWebChatStreamsWhiteboardBeforeFinalResponse(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	ag, router, cleanup := setupTestAgent(t, &whiteboardLLM{mockLLMClient{reply: "Final explanation."}})
	defer cleanup()
	ag.GetToolsRegistry().Register(tools.NewWhiteboardTool(t.TempDir()))
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)

	form := url.Values{"session_id": {"flow"}, "message": {"Draw the request flow."}}
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusOK, recorder.Code)
	body := recorder.Body.String()
	boardEvent := strings.Index(body, "event: whiteboard\n")
	doneEvent := strings.Index(body, "event: done\n")
	require.GreaterOrEqual(t, boardEvent, 0)
	require.Greater(t, doneEvent, boardEvent)
	require.Contains(t, body[boardEvent:doneEvent], "data:image/svg+xml;base64,")
	require.Contains(t, body[doneEvent:], "Final explanation.")
	require.Contains(t, body[:boardEvent], "tool-call-detail")
	require.Contains(t, body[:boardEvent], "tool-badge-running")
}

type unavailableChatModel struct{ mockLLMClient }

func (*unavailableChatModel) ChatStream(context.Context, llm.ChatRequest, func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	return nil, fmt.Errorf("unknown model <offline>")
}

func TestWebStreamFailureIsSeparateFromSyncedTranscript(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t, &unavailableChatModel{})
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	form := url.Values{"session_id": {"chat-offline"}, "message": {"Hello"}}
	req := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	_, data, ok := strings.Cut(recorder.Body.String(), "event: done\ndata: ")
	require.True(t, ok)
	var event map[string]any
	require.NoError(t, json.Unmarshal([]byte(data), &event))
	require.Contains(t, event["error"], "unknown model <offline>")
	require.NotContains(t, event, "html")
}

type pausedBoardModel struct {
	whiteboardLLM
	finish chan struct{}
}

func (m *pausedBoardModel) ChatStream(ctx context.Context, req llm.ChatRequest, emit func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		select {
		case <-m.finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return m.whiteboardLLM.ChatStream(ctx, req, emit)
}

func TestRefreshReplaysAndFollowsSameWebTurn(t *testing.T) {
	model := &pausedBoardModel{whiteboardLLM: whiteboardLLM{mockLLMClient{reply: "Final explanation."}}, finish: make(chan struct{})}
	ag, router, cleanup := setupTestAgent(t, model)
	defer cleanup()
	ag.GetToolsRegistry().Register(tools.NewWhiteboardTool(t.TempDir()))
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()
	release := sync.OnceFunc(func() { close(model.finish) })
	defer release()
	client := server.Client()
	client.Timeout = 5 * time.Second
	original, err := client.PostForm(server.URL+"/chat/send?stream=1", url.Values{"session_id": {"flow"}, "message": {"draw"}})
	require.NoError(t, err)
	original.Body.Close()
	resumed, err := client.Get(server.URL + "/chat/live?session_id=flow")
	require.NoError(t, err)
	defer resumed.Body.Close()
	require.Equal(t, http.StatusOK, resumed.StatusCode)
	release()
	body, err := io.ReadAll(resumed.Body)
	require.NoError(t, err)
	transcript := string(body)
	require.Contains(t, transcript, "event: steps")
	require.Equal(t, 1, strings.Count(transcript, "event: whiteboard"))
	require.Equal(t, 1, strings.Count(transcript, "event: done"))
	require.Contains(t, transcript, "Final explanation.")
}

func TestWebBackupDoesNotRequireModelCredentials(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, &envs.Env{}, logger.NewDefault()).RegisterRoutes(router)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/backup", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), "Database backup")
}

func TestOlderChatPagesKeepCursorAcrossNewArrivals(t *testing.T) {
	ag, router, done := setupTestAgent(t)
	defer done()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	store := ag.GetSessionStore()
	for i := 1; i <= 145; i++ {
		require.NoError(t, store.AddMessage(t.Context(), "pages", llm.Message{Role: "user", Content: fmt.Sprintf("fixture-%03d", i)}))
	}
	messages, cursor, err := store.ChatHistoryPage(t.Context(), "pages", "", "")
	require.NoError(t, err)
	require.Len(t, messages, 60)
	require.Equal(t, "fixture-086", messages[0].Content)
	require.NoError(t, store.AddMessage(t.Context(), "pages", llm.Message{Role: "user", Content: "new arrival"}))
	read := func(path string) (string, string) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, 200, rec.Code)
		var page struct{ HTML, Cursor string }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		return page.HTML, page.Cursor
	}
	html, older := read("/chat/history?session_id=pages&before=" + cursor)
	require.Contains(t, html, "fixture-026")
	require.Contains(t, html, "fixture-085")
	require.NotContains(t, html, "fixture-086")
	html, end := read("/chat/history?session_id=pages&before=" + older)
	require.Empty(t, end)
	require.Contains(t, html, "fixture-001")
	require.NotContains(t, html, "fixture-026")
	html, same := read("/chat/sync?session_id=pages&after_count=145&from=" + cursor)
	require.Equal(t, cursor, same)
	require.Contains(t, html, "fixture-086")
	require.Contains(t, html, "new arrival")
}

func TestWebChatSyncRendersOneCompletedToolTurn(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	store := ag.GetSessionStore()
	ctx := context.Background()
	for _, message := range []llm.Message{
		{Role: llm.RoleUser, Content: "Find the result"},
		{Role: llm.RoleAssistant, Content: "Checking", ToolCalls: []llm.ToolCall{{ID: "one", Function: llm.ToolCallFunction{Name: "search"}}}},
		{Role: llm.RoleTool, ToolCallID: "one", Content: "Found it"},
		{Role: llm.RoleAssistant, Content: "Here is the final result"},
	} {
		require.NoError(t, store.AddMessage(ctx, "turn", message))
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/sync?session_id=turn&after_count=2", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var snapshot struct {
		HTML  string `json:"html"`
		Count int    `json:"total_count"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &snapshot))
	require.Equal(t, 4, snapshot.Count)
	require.Equal(t, 1, strings.Count(snapshot.HTML, "bubble-assistant"))
	require.Contains(t, snapshot.HTML, "Found it")
	require.Equal(t, 1, strings.Count(snapshot.HTML, "Here is the final result"))
}

func TestWebChatSyncRendersBackgroundReviewNotice(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	ctx := context.Background()
	store := ag.GetSessionStore()
	require.NoError(t, store.AddMessage(ctx, "review", llm.Message{Role: llm.RoleAssistant, Content: "Finished the task."}))
	require.NoError(t, store.SaveReviewNotice(ctx, "review", "**Background review**\n\nUpdated a skill."))

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/sync?session_id=review&after_count=1", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var snapshot struct {
		HTML    string `json:"html"`
		Sidebar string `json:"sidebar_html"`
		Count   int    `json:"total_count"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &snapshot))
	require.Equal(t, 2, snapshot.Count)
	require.Contains(t, snapshot.HTML, `class="chat-compact-notice" dir="auto" role="status"`)
	require.Regexp(t, `<strong[^>]*>Background review</strong>`, snapshot.HTML)
	require.Contains(t, snapshot.Sidebar, "Updated a skill.")
}

func TestWebDownloadOpensWorkspaceFilesSafely(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	require.NoError(t, os.Mkdir(workspace, 0700))
	name := "report+notes & summary.txt"
	path := filepath.Join(workspace, name)
	require.NoError(t, os.WriteFile(path, []byte("report"), 0600))
	outside := filepath.Join(dir, "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("outside"), 0600))
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "escape.txt")))
	handlers.NewWebHandler(ag, nil, nil, nil, &envs.Env{WorkspaceDir: workspace, RouterBaseURL: "http://localhost", RouterAPIKey: "test"}, logger.NewDefault()).RegisterRoutes(router)
	for _, file := range []string{name, path} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/file?path="+url.QueryEscape(file), nil))
		require.Equal(t, http.StatusOK, response.Code)
		require.Equal(t, "report", response.Body.String())
		require.Contains(t, response.Header().Get("Content-Disposition"), "attachment")
	}
	for _, file := range []string{outside, "escape.txt"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/file?path="+url.QueryEscape(file), nil))
		require.GreaterOrEqual(t, response.Code, 400)
	}
}

func TestWebHeartbeatShowsReadyWithoutModelCredentials(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, &envs.Env{}, logger.NewDefault()).RegisterRoutes(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/heartbeat", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `data-phase="ready"`)
}

func TestWebChatSyncDiscoversTelegramSession(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)

	poll := func(since string) map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/chat/sync?sidebar="+since, nil))
		require.Equal(t, http.StatusOK, response.Code)
		var snapshot map[string]any
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &snapshot))
		return snapshot
	}
	before := poll("")
	require.NotEmpty(t, before["sidebar_revision"])
	require.NotContains(t, poll(before["sidebar_revision"].(string)), "sidebar_html")
	require.NoError(t, ag.GetSessionStore().AddMessage(context.Background(), "tg:-123:topic:77", llm.Message{Role: llm.RoleUser, Content: "Hello from Telegram"}))

	after := poll(before["sidebar_revision"].(string))
	require.Contains(t, after["sidebar_html"], `data-session-key="tg:-123:topic:77"`)
	require.Contains(t, after["sidebar_html"], "Hello from Telegram")
}

func TestWebConversationSidebarPaginatesAndSearchesOlderSessions(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	store := ag.GetSessionStore()
	require.NoError(t, store.SetSessionTitle(t.Context(), "chat-old", "Original archive"))
	require.NoError(t, store.AddMessage(t.Context(), "chat-old", llm.Message{Role: llm.RoleUser, Content: "This conversation holds the Lantern calibration note."}))
	require.NoError(t, store.AddMessage(t.Context(), "tg:-41", llm.Message{Role: llm.RoleUser, Content: "Lantern checkout in Telegram"}))
	for i := range 50 {
		id := fmt.Sprintf("chat-new-%02d", i)
		require.NoError(t, store.SetSessionTitle(t.Context(), id, fmt.Sprintf("Current report %02d", i)))
	}

	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, response.Code)
		return response
	}
	page := func(values url.Values) map[string]any {
		t.Helper()
		var data map[string]any
		require.NoError(t, json.Unmarshal(get("/chat/sessions?"+values.Encode()).Body.Bytes(), &data))
		return data
	}
	initial := get("/chat?session_id=chat-new-49").Body.String()
	require.Contains(t, initial, "Current report 49")
	require.NotContains(t, initial, "Original archive")
	require.Equal(t, 24, strings.Count(initial, `data-session-row="`))
	olderActive := get("/chat?session_id=chat-old").Body.String()
	require.Contains(t, olderActive, `id="session-header-title" dir="auto">Original archive`)
	first := page(url.Values{"session_id": {"chat-new-49"}})
	next := first["sidebar_next"].(string)
	require.NotEmpty(t, next)
	second := page(url.Values{"session_id": {"chat-new-49"}, "before": {next}})
	require.NotContains(t, second["sidebar_html"], `data-session-row="chat-new-49"`)
	require.Equal(t, 24, strings.Count(second["sidebar_html"].(string), `data-session-row="`))
	last := page(url.Values{"session_id": {"chat-new-49"}, "before": {second["sidebar_next"].(string)}})
	require.Contains(t, last["sidebar_html"], "Original archive")
	require.Empty(t, last["sidebar_next"])

	search := page(url.Values{"q": {"Lantern calibration"}})
	require.Contains(t, search["sidebar_html"], "Original archive")
	require.NotContains(t, search["sidebar_html"], "Current report")
	search = page(url.Values{"q": {"Lantern"}, "hide_telegram": {"1"}})
	require.NotContains(t, search["sidebar_html"], "tg:-41")
	require.Contains(t, page(url.Values{"q": {"original arch"}})["sidebar_html"], "Original archive")
	require.Empty(t, page(url.Values{"q": {"zzyzx"}})["sidebar_html"])
	require.Contains(t, page(url.Values{"pins": {"chat-old"}})["sidebar_extra_html"], "Original archive")
	hiddenPage := page(url.Values{"hide_telegram": {"1"}})
	require.NotContains(t, hiddenPage["sidebar_html"], "tg:-41")
	require.Contains(t, hiddenPage["sidebar_extra_html"], "tg:-41", "recent hidden rows still inform the Telegram unread indicator")
}

func TestWebChatRenamePersistsAndEscapesTitle(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	input := url.Values{"session_id": {"tg:42"}, "title": {"My <project>"}}
	request := httptest.NewRequest(http.MethodPost, "/chat/session/rename", strings.NewReader(input.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "My &lt;project&gt;", response.Body.String())

	title, err := ag.GetSessionStore().GetSessionTitle(context.Background(), "tg:42")
	require.NoError(t, err)
	require.Equal(t, "My <project>", title)
}

type settingsModelsLLM struct {
	mockLLMClient
	calls int
}

func (m *settingsModelsLLM) ListModels(context.Context) ([]string, error) {
	m.calls++
	return []string{"catalog-model"}, nil
}

func TestSettingsRendersBeforeFetchingModelCatalog(t *testing.T) {
	model := &settingsModelsLLM{}
	ag, router, cleanup := setupTestAgent(t, model)
	defer cleanup()
	env := &envs.Env{RouterBaseURL: "http://localhost", RouterAPIKey: "fixture", RouterModel: "current-model"}
	handlers.NewWebHandler(ag, nil, nil, nil, env, logger.NewDefault()).RegisterRoutes(router)

	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/settings", nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.Zero(t, model.calls)
	require.NotContains(t, page.Body.String(), `value="fixture"`)
	require.NotContains(t, page.Body.String(), `type="password"`)
	require.Contains(t, page.Body.String(), `value="current-model"`)
	require.Contains(t, page.Body.String(), `name="pinned_memory_chars"`)
	require.Contains(t, page.Body.String(), `hx-trigger="load, click"`)

	catalog := httptest.NewRecorder()
	router.ServeHTTP(catalog, httptest.NewRequest(http.MethodGet, "/settings/models", nil))
	require.Equal(t, http.StatusOK, catalog.Code)
	require.Equal(t, 1, model.calls)
	require.Contains(t, catalog.Body.String(), `value="catalog-model"`)
	require.NotContains(t, catalog.Body.String(), `name="router_model"`)
}

func TestMemoryPanelPinAndLengthErrors(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	item, err := ag.GetMemoryManager().SaveNew(context.Background(), "رنگ كِيف")
	require.NoError(t, err)
	request := func(method, path, content string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(url.Values{"content": {content}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	path := "/memories/" + item.ID
	require.Contains(t, request(http.MethodGet, "/memories?q="+url.QueryEscape("کیف"), "").Body.String(), item.ID)
	require.Contains(t, request(http.MethodPut, path+"/pin?pinned=true", "").Body.String(), "Unpin")
	require.Contains(t, request(http.MethodPut, path, "Updated fact").Body.String(), "Unpin")
	require.Equal(t, http.StatusBadRequest, request(http.MethodPut, path, strings.Repeat("ژ", 181)).Code)
	require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/memories/add", strings.Repeat("ژ", 181)).Code)
	require.NotContains(t, request(http.MethodPut, path+"/pin?pinned=false", "").Body.String(), "Unpin")
}

func TestPromptDefaultsToMostRecentlyActiveConversation(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	store := ag.GetSessionStore()
	require.NoError(t, store.SetSessionTitle(t.Context(), "older", "Older conversation"))
	created := httptest.NewRecorder()
	router.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/chat/new", nil))
	require.Equal(t, http.StatusSeeOther, created.Code)
	selected := strings.TrimPrefix(created.Header().Get("Location"), "/chat?session_id=")
	require.NotEmpty(t, selected)
	require.NoError(t, store.AddMessage(t.Context(), "older", llm.Message{Role: llm.RoleUser, Content: "New activity in an old conversation"}))

	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/prompt", nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `name="session_id" value="older"`)
	require.Contains(t, page.Body.String(), "Estimated reusable share")
	require.NotContains(t, page.Body.String(), "Warm / Cacheable")

	page = httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/prompt?session_id="+selected, nil))
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `name="session_id" value="`+selected+`"`)
}

func TestWebChatRejectsInvisibleOnlyMessage(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	req := httptest.NewRequest(http.MethodPost, "/chat/send", strings.NewReader(url.Values{"message": {" \u200c\u200b\t"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	out := httptest.NewRecorder()
	router.ServeHTTP(out, req)
	require.Equal(t, http.StatusBadRequest, out.Code)
	count, err := ag.GetSessionStore().GetHistoryCount(t.Context(), "web-default")
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestWebNewConversationKeepsCreationCalendar(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	env := &envs.Env{RouterBaseURL: "http://example.test", RouterAPIKey: "fixture"}
	handlers.NewWebHandler(ag, nil, nil, nil, env, logger.NewDefault()).RegisterRoutes(router)

	for _, test := range []struct{ createdWith, viewedWith, calendar string }{
		{"fa", "en", "Tehran, Jalali"},
		{"en", "fa", "UTC"},
		{"ar", "fa", "UTC"},
	} {
		t.Run(test.createdWith, func(t *testing.T) {
			env.AgentDefaultLanguage = test.createdWith
			newChat := httptest.NewRecorder()
			router.ServeHTTP(newChat, httptest.NewRequest(http.MethodPost, "/chat/new?lang="+test.createdWith, nil))
			require.Equal(t, http.StatusSeeOther, newChat.Code)
			target, err := url.Parse(newChat.Header().Get("Location"))
			require.NoError(t, err)
			sessionID := target.Query().Get("session_id")
			require.NotEmpty(t, sessionID)
			env.AgentDefaultLanguage = test.viewedWith
			inspect := httptest.NewRecorder()
			router.ServeHTTP(inspect, httptest.NewRequest(http.MethodGet, "/prompt?session_id="+url.QueryEscape(sessionID)+"&lang="+test.viewedWith, nil))
			require.Equal(t, http.StatusOK, inspect.Code)
			require.Contains(t, inspect.Body.String(), "Session start date ("+test.calendar+"):")
		})
	}
}

func TestSettingsSavePreservesPanelLanguage(t *testing.T) {
	for _, tc := range []struct{ name, initial, pref, posted, want, wantDefault string }{
		{"Persian panel English default", "en", "fa", "en", "en", "en"},
		{"English panel Persian default", "fa", "en", "fa", "fa", "fa"},
		{"missing language field", "fa", "", "", "fa", "fa"},
		{"new default without override", "en", "", "fa", "fa", "fa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ag, router, cleanup := setupTestAgent(t)
			defer cleanup()
			db, err := sql.Open("sqlite", ":memory:")
			require.NoError(t, err)
			defer db.Close()
			db.SetMaxOpenConns(1)
			env := &envs.Env{AgentDefaultLanguage: tc.initial}
			store, err := settings.NewStore(db, env)
			require.NoError(t, err)
			handlers.NewWebHandler(ag, nil, nil, store, env, logger.NewDefault()).RegisterRoutes(router)
			form := url.Values{"router_base_url": {store.Get().RouterBaseURL}}
			if tc.posted != "" {
				form.Set("default_language", tc.posted)
			}
			for _, method := range []string{"POST", "GET"} {
				path := "/settings"
				if method == "POST" {
					path += "/save"
				}
				req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if tc.pref != "" {
					req.AddCookie(&http.Cookie{Name: "agent_lang", Value: tc.pref})
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				require.Equal(t, 200, w.Code)
				require.Contains(t, w.Body.String(), `<html lang="`+tc.want+`"`)
				for _, cookie := range w.Result().Cookies() {
					require.NotEqual(t, "agent_lang", cookie.Name)
				}
			}
			require.False(t, store.Get().SafetyGuardEnabled)
			require.Equal(t, tc.wantDefault, store.Get().DefaultLanguage)
		})
	}
}

func TestSettingsSaveAcceptsUnlimitedAndCustomToolIterationLimits(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	store, err := settings.NewStore(db, nil)
	require.NoError(t, err)
	handlers.NewWebHandler(ag, nil, nil, store, nil, logger.NewDefault()).RegisterRoutes(router)
	require.Equal(t, 1000, store.Get().MaxToolIterations)
	for _, tt := range []struct {
		input string
		code  int
		want  int
	}{
		{"0", http.StatusOK, 0},
		{"250", http.StatusOK, 250},
		{"-1", http.StatusBadRequest, 250},
	} {
		form := url.Values{"router_base_url": {store.Get().RouterBaseURL}, "max_tool_iterations": {tt.input}}
		req := httptest.NewRequest(http.MethodPost, "/settings/save", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, tt.code, w.Code)
		require.Equal(t, tt.want, store.Get().MaxToolIterations)
	}
}
