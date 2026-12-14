package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type mockLLMClient struct {
	reply string
}

func (m *mockLLMClient) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	return &llm.ChatResponse{
		ID:    "mock-resp-1",
		Model: "mock-model",
		Choices: []llm.Choice{
			{
				Index: 0,
				Message: llm.Message{
					Role:    llm.RoleAssistant,
					Content: m.reply,
				},
				FinishReason: "stop",
			},
		},
		Usage: llm.Usage{
			PromptTokens:     50,
			CompletionTokens: 20,
			TotalTokens:      70,
			PromptTokensDetails: &llm.PromptTokensDetails{
				CachedTokens: 30,
			},
		},
	}, nil
}

func (m *mockLLMClient) ChatStream(ctx context.Context, req llm.ChatRequest, onChunk func(chunk *llm.StreamChunk) error) (*llm.ChatResponse, error) {
	_ = onChunk(&llm.StreamChunk{
		Choices: []llm.StreamChoice{
			{
				Delta: llm.StreamDelta{Content: m.reply},
			},
		},
	})
	return m.Chat(ctx, req)
}

func (m *mockLLMClient) ListModels(ctx context.Context) ([]string, error) {
	return []string{"mock-model-1", "mock-model-2"}, nil
}

func setupTestAgent(t *testing.T, clients ...llm.Client) (*agent.Agent, *gin.Engine, func()) {
	return setupTestAgentWithPool(t, 0, clients...)
}

func setupTestAgentWithPool(t *testing.T, maxOpen int, clients ...llm.Client) (*agent.Agent, *gin.Engine, func()) {
	gin.SetMode(gin.TestMode)

	tmpDir, err := os.MkdirTemp("", "agent_handler_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	soulPath := filepath.Join(tmpDir, "SOUL.md")
	if err := os.WriteFile(soulPath, []byte("# Test Lili\nYou are a helpful assistant."), 0644); err != nil {
		t.Fatalf("failed to write soul: %v", err)
	}

	store, err := database.New(context.Background(), filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}

	db := store.SQL
	if maxOpen > 0 {
		db.SetMaxOpenConns(maxOpen)
	}
	memMgr, err := tools.NewMemoryManager(db)
	if err != nil {
		t.Fatalf("failed to create memory manager: %v", err)
	}

	sessionStore, err := agent.NewSessionStore(db)
	if err != nil {
		t.Fatalf("failed to create session store: %v", err)
	}

	reg := tools.NewRegistry()
	reg.Register(tools.NewMemoryTool(memMgr))

	promptMgr := prompt.NewManager(soulPath)
	var mockLLM llm.Client = &mockLLMClient{reply: "Hello from Lili Agent!"}
	if len(clients) > 0 {
		mockLLM = clients[0]
	}
	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})

	ag := agent.NewAgent(mockLLM, reg, promptMgr, memMgr, sessionStore, log)
	handler := handlers.NewAgentHandler(ag, log)

	router := gin.New()
	apiGroup := router.Group("/api/v1")
	handler.RegisterRoutes(apiGroup, nil, nil)

	cleanup := func() {
		_ = db.Close()
		_ = os.RemoveAll(tmpDir)
	}

	return ag, router, cleanup
}

func TestAgentRoutePermissionMapping(t *testing.T) {
	ag, _, cleanup := setupTestAgent(t)
	defer cleanup()
	handler := handlers.NewAgentHandler(ag, logger.NewDefault())
	router := gin.New()
	handler.RegisterRoutes(router.Group("/api/v1"), func(permission types.Permission) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Header("X-Test-Permission", string(permission))
			c.AbortWithStatus(http.StatusNoContent)
		}
	}, nil)

	for _, route := range []struct {
		method     string
		path       string
		permission types.Permission
	}{
		{http.MethodPost, "/chat", types.PermissionAgentChat},
		{http.MethodGet, "/chat/stream", types.PermissionAgentChat},
		{http.MethodPost, "/chat/stream", types.PermissionAgentChat},
		{http.MethodGet, "/sessions/example", types.PermissionAgentChat},
		{http.MethodDelete, "/sessions/example", types.PermissionAgentChat},
		{http.MethodGet, "/tools", types.PermissionAgentChat},
		{http.MethodGet, "/prompt", types.PermissionAgentPromptRead},
		{http.MethodPost, "/prompt/preview", types.PermissionAgentPromptRead},
		{http.MethodGet, "/memories", types.PermissionAgentPromptRead},
		{http.MethodPut, "/prompt", types.PermissionAgentPromptWrite},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(route.method, "/api/v1/agent"+route.path, nil))
			require.Equal(t, string(route.permission), response.Header().Get("X-Test-Permission"))
			require.Equal(t, http.StatusNoContent, response.Code)
		})
	}
}

func TestAgentAPIAllowsConfiguredPermissions(t *testing.T) {
	ag, _, cleanup := setupTestAgent(t)
	defer cleanup()
	handler := handlers.NewAgentHandler(ag, logger.NewDefault())
	router := gin.New()
	handler.RegisterRoutes(router.Group("/api/v1"), middleware.RequirePermission, func(c *gin.Context) {
		c.Set(string(types.ContextKeyAuthInfo), &types.AuthInfo{
			Permissions: []types.Permission{types.PermissionAgentChat, types.PermissionAgentPromptRead, types.PermissionAgentPromptWrite},
		})
		c.Next()
	})

	for _, tc := range []struct {
		method string
		path   string
		body   string
		want   string
	}{
		{http.MethodGet, "/tools", "", "manage_memory"},
		{http.MethodGet, "/prompt", "", "Test Lili"},
		{http.MethodPut, "/prompt", `{"content":"Test persona update"}`, "Persona updated successfully"},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(tc.method, "/api/v1/agent"+tc.path, bytes.NewBufferString(tc.body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), tc.want)
	}
}

func TestAgentChat(t *testing.T) {
	_, router, cleanup := setupTestAgent(t)
	defer cleanup()

	body := []byte(`{"session_id": "test-session", "message": "Hi Lili"}`)
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/agent/chat", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Code int                     `json:"code"`
		Data types.AgentChatResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if resp.Data.Reply != "Hello from Lili Agent!" {
		t.Errorf("unexpected reply: %s", resp.Data.Reply)
	}
	if resp.Data.Usage.TotalTokens != 70 {
		t.Errorf("expected 70 total tokens, got %d", resp.Data.Usage.TotalTokens)
	}
}

func TestPromptInspectAndEdit(t *testing.T) {
	_, router, cleanup := setupTestAgent(t)
	defer cleanup()

	// 1. GET prompt
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/agent/prompt", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
	}

	var inspectResp struct {
		Code int                         `json:"code"`
		Data types.PromptInspectResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &inspectResp); err != nil {
		t.Fatalf("failed to unmarshal inspect response: %v", err)
	}

	if len(inspectResp.Data.Sections) == 0 {
		t.Errorf("expected prompt sections, got 0")
	}

	// 2. PUT prompt (update soul)
	newSoul := "# Updated Persona\nYou are an advanced code agent."
	body, _ := json.Marshal(types.UpdateSoulRequest{Content: newSoul})
	putReq, _ := http.NewRequest(http.MethodPut, "/api/v1/agent/prompt", bytes.NewBuffer(body))
	putReq.Header.Set("Content-Type", "application/json")
	putW := httptest.NewRecorder()
	router.ServeHTTP(putW, putReq)

	if putW.Code != http.StatusOK {
		t.Fatalf("expected status 200 on update, got %d: %s", putW.Code, putW.Body.String())
	}

	// 3. POST preview
	previewBody := []byte(`{"message": "What is SQLite?", "session_id": "test-session"}`)
	prevReq, _ := http.NewRequest(http.MethodPost, "/api/v1/agent/prompt/preview", bytes.NewBuffer(previewBody))
	prevReq.Header.Set("Content-Type", "application/json")
	prevW := httptest.NewRecorder()
	router.ServeHTTP(prevW, prevReq)

	if prevW.Code != http.StatusOK {
		t.Fatalf("expected status 200 on preview, got %d: %s", prevW.Code, prevW.Body.String())
	}

	var previewResp struct {
		Code int                         `json:"code"`
		Data types.PromptPreviewResponse `json:"data"`
	}
	if err := json.Unmarshal(prevW.Body.Bytes(), &previewResp); err != nil {
		t.Fatalf("failed to unmarshal preview response: %v", err)
	}

	if len(previewResp.Data.Messages) == 0 {
		t.Errorf("expected preview messages, got 0")
	}
}

func TestToolsAndMemoriesEndpoints(t *testing.T) {
	_, router, cleanup := setupTestAgent(t)
	defer cleanup()

	// 1. GET tools
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/agent/tools", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", w.Code, w.Body.String())
	}

	// 2. GET memories
	reqMem, _ := http.NewRequest(http.MethodGet, "/api/v1/agent/memories", nil)
	wMem := httptest.NewRecorder()
	router.ServeHTTP(wMem, reqMem)

	if wMem.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", wMem.Code, wMem.Body.String())
	}
}

// Inspecting a chat before its first message must not freeze the operator's draft pins.
func TestPromptEndpointShowsFrozenPinsForStartedSessions(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	ctx := context.Background()
	memory := ag.GetMemoryManager()
	first, err := memory.SaveNew(ctx, "pin-before-first-message")
	require.NoError(t, err)
	require.NoError(t, memory.SetPinned(ctx, first.ID, true))
	require.NoError(t, memory.Save(ctx, "notes-only-find-by-search"))

	inspect := func(session string) string {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/agent/prompt?session_id="+session, nil))
		require.Equal(t, http.StatusOK, w.Code)
		var reply struct {
			Data types.PromptInspectResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
		require.NotContains(t, reply.Data.SystemPrompt, "notes-only-find-by-search")
		return reply.Data.SystemPrompt
	}
	require.Contains(t, inspect("snapshot"), "pin-before-first-message")
	require.NoError(t, memory.Update(ctx, first.ID, "pin-at-first-message"))
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/agent/chat", bytes.NewBufferString(`{"session_id":"snapshot","message":"notes-only-find-by-search"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, memory.Update(ctx, first.ID, "pin-for-next-session"))
	require.Contains(t, inspect("snapshot"), "pin-at-first-message")
	require.NotContains(t, inspect("snapshot"), "pin-for-next-session")
	require.Contains(t, inspect("fresh"), "pin-for-next-session")
}
