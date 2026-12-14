package handlers_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/browser/browsertest"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type browserHandoffModel struct{ mockLLMClient }

func (m *browserHandoffModel) ChatStream(ctx context.Context, req llm.ChatRequest, chunk func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		return m.mockLLMClient.ChatStream(ctx, req, chunk)
	}
	return &llm.ChatResponse{Choices: []llm.Choice{{FinishReason: "tool_calls", Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "handoff", Type: "function", Function: llm.ToolCallFunction{Name: "browser", Arguments: `{"action":"handoff"}`}}}}}}}, nil
}

func TestWebBrowserHandoffSurvivesStreamDisconnect(t *testing.T) {
	var resumed atomic.Bool
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := browser.State{BrowserID: "browser1", State: "human", Generation: "g1"}
		if r.URL.Path == "/control" {
			resumed.Store(true)
		}
		if resumed.Load() {
			state.State = "agent"
			state.Generation = "g2"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(state)
	}))
	defer worker.Close()
	client, err := browsertest.NewClient(worker.URL, strings.Repeat("x", 32), "")
	require.NoError(t, err)
	ag, router, cleanup := setupTestAgent(t, &browserHandoffModel{mockLLMClient{reply: "Continued after manual input."}})
	defer cleanup()
	router.Use(func(c *gin.Context) { c.Set("web_roles", []string{"admin"}) })
	ag.GetToolsRegistry().Register(tools.NewBrowserTool(client, nil, func() string { return "en" }, t.TempDir()))
	panel := handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault())
	panel.SetBrowser(client)
	panel.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()
	defer resumed.Store(true)
	httpClient := server.Client()
	httpClient.Timeout = 8 * time.Second
	flow := url.Values{"session_id": {"chat-fixture"}, "message": {"Open the private portal."}}
	send, err := http.NewRequest("POST", server.URL+"/chat/send?stream=1", strings.NewReader(flow.Encode()))
	require.NoError(t, err)
	send.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	send.Header.Set("Origin", server.URL)
	first, err := httpClient.Do(send)
	require.NoError(t, err)
	_ = first.Body.Close()
	follow, err := httpClient.Get(server.URL + "/chat/live?session_id=chat-fixture")
	require.NoError(t, err)
	defer follow.Body.Close()
	require.Equal(t, 200, follow.StatusCode)
	stream := bufio.NewReader(follow.Body)
	event := ""
	for !strings.Contains(event, "Your input is needed") {
		line, err := stream.ReadString('\n')
		require.NoError(t, err)
		event += line
	}
	require.Contains(t, event, "/browser?session_id=chat-fixture")
	require.NotContains(t, event, "event: done")
	req, err := http.NewRequest("POST", server.URL+"/browser/control?session_id=chat-fixture", strings.NewReader(`{"action":"resume","generation":"g1"}`))
	require.NoError(t, err)
	req.Header.Set("Origin", server.URL)
	req.Header.Set("Content-Type", "application/json")
	reply, err := httpClient.Do(req)
	require.NoError(t, err)
	reply.Body.Close()
	require.Equal(t, 200, reply.StatusCode)
	tail, err := io.ReadAll(stream)
	require.NoError(t, err)
	require.Contains(t, string(tail), "Continued after manual input.")
	require.Equal(t, 1, strings.Count(string(tail), "event: done"))
}
