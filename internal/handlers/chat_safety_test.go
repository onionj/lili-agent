package handlers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type webSafetyModel struct {
	mockLLMClient
	externalPath string
}

func (m *webSafetyModel) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	if req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
		return m.mockLLMClient.Chat(ctx, req)
	}
	function := llm.ToolCallFunction{Name: "run_code", Arguments: `{"language":"bash","code":"printf 'reboot' >> marker.txt"}`}
	if m.externalPath != "" {
		args, err := json.Marshal(map[string]string{"action": "delete", "path": m.externalPath})
		if err != nil {
			return nil, err
		}
		function = llm.ToolCallFunction{Name: "file_ops", Arguments: string(args)}
	}
	return &llm.ChatResponse{Choices: []llm.Choice{{
		FinishReason: "tool_calls",
		Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID: "safety-fixture", Type: "function", Function: function,
		}, {ID: "second-fixture", Type: "function", Function: llm.ToolCallFunction{Name: "run_code", Arguments: `{"language":"bash","code":"printf ok > second-marker"}`}}}},
	}}}, nil
}

func (m *webSafetyModel) ChatStream(ctx context.Context, req llm.ChatRequest, _ func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func TestWebChatSafetyDecision(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		reject, expires, stream bool
		file                    bool
	}{
		{name: "approve after reopening", stream: true},
		{name: "reject after reopening", reject: true},
		{name: "expire with tab closed", expires: true, stream: true},
		{name: "approve external deletion after reopening", file: true, stream: true},
		{name: "reject external deletion after reopening", file: true, reject: true},
		{name: "expire external deletion with tab closed", file: true, expires: true, stream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const session = "web-safety-fixture"
				root := t.TempDir()
				marker := filepath.Join(root, "marker.txt")
				model := &webSafetyModel{mockLLMClient: mockLLMClient{reply: "Fixture turn finished."}}
				approvalLabel := "Approve and run"
				assertUntouched := func() { require.NoFileExists(t, marker) }
				if tc.file {
					marker = filepath.Join(t.TempDir(), "outside.txt")
					model.externalPath = marker
					approvalLabel = "Approve deletion"
					require.NoError(t, os.WriteFile(marker, []byte("fixture"), 0600))
					assertUntouched = func() {
						data, err := os.ReadFile(marker)
						require.NoError(t, err)
						require.Equal(t, "fixture", string(data))
					}
				}
				// A single connection keeps SQLite WAL retry timers out of the virtual Safety clock.
				ag, router, cleanup := setupTestAgentWithPool(t, 1, model)
				defer cleanup()
				router.Use(func(c *gin.Context) {
					if c.GetHeader("X-Test-Viewer") != "yes" {
						c.Set("web_roles", []string{"admin"})
					}
					c.Next()
				})
				manager := safety.NewManager(true)
				ag.GetToolsRegistry().Register(tools.NewCodeRunnerTool(root, time.Second, manager))
				ag.GetToolsRegistry().Register(tools.NewHostFileOpsTool(root, manager))
				handlers.NewWebHandler(ag, nil, manager, nil, nil, logger.NewDefault()).RegisterRoutes(router)

				request := func(method, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
					req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					for key, value := range headers {
						req.Header.Set(key, value)
					}
					res := httptest.NewRecorder()
					router.ServeHTTP(res, req)
					return res
				}
				sendPath := "/chat/send"
				if tc.stream {
					sendPath += "?stream=1"
				}
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					done <- request(http.MethodPost, sendPath, url.Values{"session_id": {session}, "message": {"Run the fixture."}}, nil)
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("turn returned before Safety decision")
				default:
				}
				require.True(t, ag.IsSessionRunning(session))
				require.NoFileExists(t, filepath.Join(root, "second-marker"))
				finish := func() { require.Equal(t, http.StatusOK, (<-done).Code) }
				assertUntouched()
				pending := manager.ListPending()
				require.Len(t, pending, 1)
				id := pending[0].ID
				pageURL := "/chat?session_id=" + session
				form := url.Values{"session_id": {session}, "request_id": {id}, "decision": {"approve"}}
				decide := func(headers map[string]string) *httptest.ResponseRecorder {
					return request(http.MethodPost, "/chat/safety/decision", form, headers)
				}

				// A second request opens a fresh page with no browser-side state.
				time.Sleep(time.Minute)
				reopened := request(http.MethodGet, pageURL, nil, nil)
				value := `value="` + id + `"`
				require.True(t, strings.Contains(reopened.Body.String(), value), "approval missing after reopening")
				require.Contains(t, reopened.Body.String(), fmt.Sprintf(`data-safety-deadline="%d"`, pending[0].ExpiresAt.UnixMilli()))
				require.True(t, strings.Contains(reopened.Body.String(), approvalLabel), "approve button missing")
				require.True(t, strings.Contains(reopened.Body.String(), "Reject"), "reject button missing")
				require.False(t, strings.Contains(request(http.MethodGet, pageURL, nil, map[string]string{"X-Test-Viewer": "yes"}).Body.String(), value), "approval visible to a viewer")
				require.False(t, strings.Contains(request(http.MethodGet, "/chat?session_id=other-web-session", nil, nil).Body.String(), value), "approval visible in another chat")
				syncURL := "/chat/sync?session_id=" + session
				syncedApprovals := func() string {
					var payload struct {
						HTML string `json:"safety_html"`
					}
					require.NoError(t, json.Unmarshal(request(http.MethodGet, syncURL, nil, nil).Body.Bytes(), &payload))
					return payload.HTML
				}
				require.Contains(t, syncedApprovals(), id)

				if tc.expires {
					time.Sleep(time.Minute)
					finish()
					require.NoFileExists(t, filepath.Join(root, "second-marker"))
					require.False(t, strings.Contains(request(http.MethodGet, pageURL, nil, nil).Body.String(), value), "expired approval visible after reopening")
					require.NotContains(t, syncedApprovals(), id)
					require.Equal(t, http.StatusConflict, decide(nil).Code)
					assertUntouched()
					return
				}

				require.Equal(t, http.StatusForbidden, decide(map[string]string{"X-Test-Viewer": "yes"}).Code)
				require.Equal(t, http.StatusForbidden, decide(map[string]string{"Sec-Fetch-Site": "cross-site"}).Code)
				_, err := manager.Decide(id, session, true)
				require.Error(t, err, "a web request requires a web decision")
				form.Set("session_id", "other-web-session")
				require.Equal(t, http.StatusConflict, decide(nil).Code)
				form.Set("session_id", session)
				if tc.reject {
					form.Set("decision", "reject")
				}
				if tc.reject {
					require.Equal(t, http.StatusOK, decide(nil).Code)
				} else {
					statuses := make(chan int, 2)
					for range 2 {
						go func() { statuses <- decide(nil).Code }()
					}
					require.ElementsMatch(t, []int{http.StatusOK, http.StatusConflict}, []int{<-statuses, <-statuses})
				}
				finish()
				if tc.reject {
					require.NoFileExists(t, filepath.Join(root, "second-marker"))
				} else {
					require.FileExists(t, filepath.Join(root, "second-marker"))
				}
				require.False(t, strings.Contains(request(http.MethodGet, pageURL, nil, nil).Body.String(), value), "decided approval visible after reopening")
				form.Set("decision", "approve")
				require.Equal(t, http.StatusConflict, decide(nil).Code)
				if tc.reject {
					assertUntouched()
				} else if tc.file {
					require.NoFileExists(t, marker)
				} else {
					result, err := os.ReadFile(marker)
					require.NoError(t, err)
					require.Equal(t, "reboot", string(result))
				}
			})
		})
	}
}
