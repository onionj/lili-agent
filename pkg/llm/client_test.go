package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRouterClient_Chat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))

		resp := `{
			"id": "chatcmpl-123",
			"model": "anthropic/claude-3.5-sonnet",
			"choices": [
				{
					"index": 0,
					"message": {
						"role": "assistant",
						"content": "Hello there! How can I help?"
					},
					"finish_reason": "stop"
				}
			],
			"usage": {
				"prompt_tokens": 10,
				"completion_tokens": 8,
				"total_tokens": 18,
				"prompt_tokens_details": {
					"cached_tokens": 5
				}
			}
		}`
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
	defer server.Close()

	client := NewRouterClient(server.URL, "test-key", "anthropic/claude-3.5-sonnet", server.Client())
	resp, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{
			{Role: RoleUser, Content: "Hi"},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, "chatcmpl-123", resp.ID)
	assert.Equal(t, "Hello there! How can I help?", resp.Choices[0].Message.Content)
	assert.Equal(t, 18, resp.Usage.TotalTokens)
	assert.Equal(t, 5, resp.Usage.PromptTokensDetails.CachedTokens)
}

func TestRouterClient_ChatStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		require.True(t, ok)

		chunks := []string{
			`data: {"id":"1","choices":[{"delta":{"content":"Hel"}}]}`,
			`data: {"id":"1","choices":[{"delta":{"content":"lo"}}]}`,
			`data: {"id":"1","choices":[{"delta":{"content":"!"},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}

		for _, chunk := range chunks {
			_, _ = fmt.Fprintf(w, "%s\n\n", chunk)
			flusher.Flush()
		}
	}))
	defer server.Close()

	client := NewRouterClient(server.URL, "test-key", "anthropic/claude-3.5-sonnet", server.Client())
	var streamed string
	resp, err := client.ChatStream(context.Background(), ChatRequest{
		Messages: []Message{
			{Role: RoleUser, Content: "Hi"},
		},
	}, func(chunk *StreamChunk) error {
		if len(chunk.Choices) > 0 {
			streamed += chunk.Choices[0].Delta.Content
		}
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, "Hello!", streamed)
	assert.Equal(t, "Hello!", resp.Choices[0].Message.Content)
}

func TestRouterClientSnapshotKeepsForegroundRoute(t *testing.T) {
	requests := make(chan struct{ Path, Key, Model string }, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		requests <- struct{ Path, Key, Model string }{r.URL.Path, r.Header.Get("Authorization"), body.Model}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
	}))
	t.Cleanup(server.Close)
	client := NewRouterClient(server.URL+"/original", "original-fixture", "original-model", server.Client())
	snapshot := client.Snapshot()
	client.UpdateConfig(server.URL+"/new", "new-fixture", "new-model")
	req := ChatRequest{Messages: []Message{{Role: RoleUser, Content: "Synthetic input"}}}
	_, err := snapshot.Chat(t.Context(), req)
	require.NoError(t, err)
	_, err = client.Chat(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, struct{ Path, Key, Model string }{"/original/chat/completions", "Bearer original-fixture", "original-model"}, <-requests)
	require.Equal(t, struct{ Path, Key, Model string }{"/new/chat/completions", "Bearer new-fixture", "new-model"}, <-requests)
}

func TestRouterClient_Chat_With9RouterSSE(t *testing.T) {
	// 9router returns SSE stream format and single-object choices even when stream=false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		body := `data: {"id":"chatcmpl-t2AEa6CqFOivnsEP-YCU-QQ","object":"chat.completion.chunk","created":1795449018,"model":"gemini-3.8-flash-n","choices":{"index":0,"delta":{"role":"assistant"},"finish_reason":null}}

data: {"id":"chatcmpl-t2AEa6CqFOivnsEP-YCU-QQ","object":"chat.completion.chunk","created":1795449018,"model":"gemini-3.8-flash-n","choices":{"index":0,"delta":{"content":"سلام. مشکل"},"finish_reason":null}}

data: {"id":"chatcmpl-t2AEa6CqFOivnsEP-YCU-QQ","object":"chat.completion.chunk","created":1795449018,"model":"gemini-3.8-flash-n","choices":{"index":0,"delta":{"content":" چیست؟"},"finish_reason":null}}

data: {"id":"chatcmpl-t2AEa6CqFOivnsEP-YCU-QQ","object":"chat.completion.chunk","created":1795449018,"model":"gemini-3.8-flash-n","choices":{"index":0,"delta":{},"finish_reason":"stop"},"usage":{"prompttokens":3556,"completiontokens":82,"totaltokens":3638}}

`
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client := NewRouterClient(server.URL, "test-key", "gemini-3.8-flash-n", server.Client())
	resp, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{
			{Role: RoleUser, Content: "سلام"},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, "سلام. مشکل چیست؟", resp.Choices[0].Message.Content)
	assert.Equal(t, 3638, resp.Usage.TotalTokens)
	assert.Equal(t, 3556, resp.Usage.PromptTokens)
	assert.Equal(t, 82, resp.Usage.CompletionTokens)
}

func TestChatStreamAcceptsDataWithoutOptionalSpace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\ndata:[DONE]\n\n")
	}))
	defer server.Close()

	client := NewRouterClient(server.URL, "", "test-model", server.Client())
	var streamed string
	response, err := client.ChatStream(context.Background(), ChatRequest{}, func(chunk *StreamChunk) error {
		streamed += chunk.Choices[0].Delta.Content
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "Hello", streamed)
	require.Equal(t, "Hello", response.Choices[0].Message.Content)
}

func TestStreamToolCallsKeepTheirIndexes(t *testing.T) {
	var first, second StreamChunk
	require.NoError(t, json.Unmarshal([]byte(`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"b","function":{"name":"second","arguments":"{\"b\":"}},{"index":0,"id":"a","function":{"name":"first","arguments":"{\"a\":"}}]}}]}`), &first))
	require.NoError(t, json.Unmarshal([]byte(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"2}"}}]}}]}`), &second))
	calls := map[int]*ToolCall{}
	mergeStreamToolCalls(calls, first.Choices[0].Delta.ToolCalls)
	mergeStreamToolCalls(calls, second.Choices[0].Delta.ToolCalls)
	result := orderedStreamToolCalls(calls)
	require.Len(t, result, 2)
	require.Equal(t, "a", result[0].ID)
	require.JSONEq(t, `{"a":1}`, result[0].Function.Arguments)
	require.Equal(t, "b", result[1].ID)
	require.JSONEq(t, `{"b":2}`, result[1].Function.Arguments)
}

func TestCallerOwnedReconnectPreservesRetryAfter(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := NewRouterClient(server.URL, "", "test", server.Client())
	_, err := client.ChatStream(WithoutInternalRetries(t.Context()), ChatRequest{}, nil)
	var status *HTTPError
	require.ErrorAs(t, err, &status)
	require.Equal(t, 12*time.Second, status.RetryAfter)
	require.Equal(t, 1, attempts)
}

func TestStreamReadsTerminalFrameWithoutTrailingNewline(t *testing.T) {
	for _, end := range []string{"data:[DONE]", `data:{"choices":[{"finish_reason":"stop"}]}`, ""} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n"+end)
		}))
		client := NewRouterClient(server.URL, "", "test", server.Client())
		resp, err := client.ChatStream(t.Context(), ChatRequest{}, nil)
		server.Close()
		if end == "" {
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, "Hello", resp.Choices[0].Message.Content)
	}
}

func TestStreamRequestsUsageAndReadsFinalUsageChunk(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			StreamOptions map[string]bool `json:"stream_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.StreamOptions["include_usage"] {
			http.Error(w, "missing stream usage option", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"total_tokens\":23}}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	client := NewRouterClient(server.URL, "", "test", server.Client())
	resp, err := client.ChatStream(t.Context(), ChatRequest{}, nil)
	require.NoError(t, err)
	require.EqualValues(t, 23, resp.Usage.TotalTokens)
}
