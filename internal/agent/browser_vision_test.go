package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/onionj/lili-agent/internal/browser/browsertest"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestBrowserVisionOnlySentToModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("image-only")) }))
	defer srv.Close()
	client, err := browsertest.NewClient(srv.URL, "mock", "")
	require.NoError(t, err)
	call := llm.ToolCall{ID: "look", Type: "function", Function: llm.ToolCallFunction{Name: "browser", Arguments: `{"action":"look"}`}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call}}}}}, {Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "done"}}}}})
	defer db.Close()
	ag.toolsRegistry.Register(tools.NewBrowserTool(client, nil, nil, t.TempDir()))
	ctx := tools.WithBrowserAccess(t.Context())
	res, err := ag.Process(ctx, "chat-vision", "Read chart")
	require.NoError(t, err)
	req := ag.llmClient.(*mockLLMClient).requests[1]
	b, err := json.Marshal(req)
	require.NoError(t, err)
	require.Contains(t, string(b), "data:image/jpeg;base64,aW1hZ2Utb25seQ==")
	require.NotContains(t, res.ToolCalls[0].Result, "aW1hZ2U")
	hist, err := ag.sessionStore.GetModelHistory(ctx, "chat-vision", 100)
	require.NoError(t, err)
	b, _ = json.Marshal(hist)
	require.NotContains(t, string(b), "aW1hZ2U")
}
