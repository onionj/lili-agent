package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type RouterClient struct {
	mu           sync.RWMutex
	baseURL      string
	apiKey       string
	defaultModel string
	httpClient   *http.Client
}

// Snapshot pins the route for a fork of a request that has already run.
func (c *RouterClient) Snapshot() *RouterClient {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return NewRouterClient(c.baseURL, c.apiKey, c.defaultModel, c.httpClient)
}

// UpdateConfig updates the router endpoint, credentials, and model dynamically
func (c *RouterClient) UpdateConfig(baseURL, apiKey, defaultModel string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if baseURL != "" {
		c.baseURL = strings.TrimSuffix(baseURL, "/")
	}
	if apiKey != "" {
		c.apiKey = apiKey
	}
	if defaultModel != "" {
		c.defaultModel = defaultModel
	}
}

// NewRouterClient creates a new client for 9router or any OpenAI-compatible provider
func NewRouterClient(baseURL, apiKey, defaultModel string, httpClient *http.Client) *RouterClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 120 * time.Second}
	}
	baseURL = strings.TrimSuffix(baseURL, "/")

	return &RouterClient{
		baseURL:      baseURL,
		apiKey:       apiKey,
		defaultModel: defaultModel,
		httpClient:   httpClient,
	}
}

type requestTimeoutKey struct{}

// WithRequestTimeout bounds a completion and overrides the default HTTP client timeout.
func WithRequestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx = context.WithValue(ctx, requestTimeoutKey{}, true)
	return context.WithTimeout(ctx, timeout)
}

func (c *RouterClient) clientForCompletion(ctx context.Context) *http.Client {
	if set, _ := ctx.Value(requestTimeoutKey{}).(bool); set {
		client := *c.httpClient
		client.Timeout = 0 // The completion context bounds all HTTP attempts.
		return &client
	}
	return c.httpClient
}

type retryOwnerKey struct{}

func WithoutInternalRetries(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryOwnerKey{}, true)
}

type HTTPError struct {
	Status     int
	RetryAfter time.Duration
	Body       string
}

func (e *HTTPError) Error() string   { return fmt.Sprintf("API error (status %d): %s", e.Status, e.Body) }
func (e *HTTPError) Transient() bool { return isRetryableError(nil, e.Status) }

func completionHTTPError(resp *http.Response, body []byte) *HTTPError {
	return &HTTPError{Status: resp.StatusCode, RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After")), Body: string(body)}
}

// ParseRetryAfter accepts the HTTP delay-seconds and HTTP-date forms.
func ParseRetryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(date))
	}
	return 0
}

// isRetryableError checks whether an HTTP error or status code is transient and can be retried
func isRetryableError(err error, statusCode int) bool {
	if statusCode == http.StatusTooManyRequests ||
		statusCode == http.StatusBadGateway ||
		statusCode == http.StatusServiceUnavailable ||
		statusCode == http.StatusGatewayTimeout ||
		statusCode == 520 || statusCode == 521 || statusCode == 522 || statusCode == 524 {
		return true
	}
	if err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "timeout") ||
			strings.Contains(errStr, "connection reset") ||
			strings.Contains(errStr, "connection refused") ||
			strings.Contains(errStr, "eof") ||
			strings.Contains(errStr, "broken pipe") {
			return true
		}
	}
	return false
}

// Chat executes a standard non-streaming chat completion request with automatic retry
func (c *RouterClient) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	c.mu.RLock()
	baseURL := c.baseURL
	apiKey := c.apiKey
	defModel := c.defaultModel
	c.mu.RUnlock()

	if req.Model == "" {
		req.Model = defModel
	}
	req.Stream = false

	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat request: %w", err)
	}

	url := baseURL + "/chat/completions"

	maxAttempts := 3
	if ctx.Value(retryOwnerKey{}) == true {
		maxAttempts = 1
	}
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("failed to create http request: %w", err)
		}

		httpReq.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}

		resp, err := c.clientForCompletion(ctx).Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("http request failed: %w", err)
			if attempt < maxAttempts && isRetryableError(err, 0) {
				backoff := time.Duration(1<<(attempt-1)) * time.Second
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, lastErr
		}

		bodyBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("failed to read response body: %w", err)
			if attempt < maxAttempts && isRetryableError(err, resp.StatusCode) {
				backoff := time.Duration(1<<(attempt-1)) * time.Second
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, lastErr
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = completionHTTPError(resp, bodyBytes)
			if attempt < maxAttempts && isRetryableError(nil, resp.StatusCode) {
				backoff := time.Duration(1<<(attempt-1)) * time.Second
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, lastErr
		}

		bodyTrimmed := bytes.TrimSpace(bodyBytes)
		if bytes.HasPrefix(bodyTrimmed, []byte("data:")) || strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			return parseSSEBytesToChatResponse(bodyTrimmed)
		}

		var chatResp ChatResponse
		if err := json.Unmarshal(bodyBytes, &chatResp); err != nil {
			if bytes.Contains(bodyTrimmed, []byte("data:")) {
				if sseResp, sseErr := parseSSEBytesToChatResponse(bodyTrimmed); sseErr == nil {
					return sseResp, nil
				}
			}
			return nil, fmt.Errorf("failed to decode response: %w (body: %s)", err, string(bodyBytes))
		}

		return &chatResp, nil
	}

	return nil, lastErr
}

func parseSSEBytesToChatResponse(data []byte) (*ChatResponse, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	var contentBuilder strings.Builder
	var finishReason string
	var usage Usage
	var id, model string
	toolCallsMap := make(map[int]*ToolCall)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		jsonStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if jsonStr == "" || jsonStr == "[DONE]" {
			continue
		}

		var chunk StreamChunk
		if err := json.Unmarshal([]byte(jsonStr), &chunk); err != nil {
			continue
		}

		if chunk.ID != "" {
			id = chunk.ID
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}

		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				contentBuilder.WriteString(choice.Delta.Content)
			}
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}
			mergeStreamToolCalls(toolCallsMap, choice.Delta.ToolCalls)
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to scan SSE response: %w", err)
	}

	return &ChatResponse{
		ID:    id,
		Model: model,
		Choices: []Choice{
			{
				Index: 0,
				Message: Message{
					Role:      RoleAssistant,
					Content:   contentBuilder.String(),
					ToolCalls: orderedStreamToolCalls(toolCallsMap),
				},
				FinishReason: finishReason,
			},
		},
		Usage: usage,
	}, nil
}

func mergeStreamToolCalls(calls map[int]*ToolCall, deltas []StreamToolCall) {
	for _, delta := range deltas {
		call := calls[delta.Index]
		if call == nil {
			call = &ToolCall{Type: "function"}
			calls[delta.Index] = call
		}
		if delta.ID != "" {
			call.ID = delta.ID
		}
		call.Function.Name += delta.Function.Name
		call.Function.Arguments += delta.Function.Arguments
	}
}

func orderedStreamToolCalls(calls map[int]*ToolCall) []ToolCall {
	order := make([]int, 0, len(calls))
	for index := range calls {
		order = append(order, index)
	}
	sort.Ints(order)
	var result []ToolCall
	for _, index := range order {
		result = append(result, *calls[index])
	}
	return result
}

// ChatStream executes a streaming chat completion request and yields chunks via callback
func (c *RouterClient) ChatStream(ctx context.Context, req ChatRequest, onChunk func(chunk *StreamChunk) error) (*ChatResponse, error) {
	c.mu.RLock()
	baseURL := c.baseURL
	apiKey := c.apiKey
	defModel := c.defaultModel
	c.mu.RUnlock()

	if req.Model == "" {
		req.Model = defModel
	}
	req.Stream = true

	payload, err := json.Marshal(struct {
		ChatRequest
		StreamOptions map[string]bool `json:"stream_options"`
	}{req, map[string]bool{"include_usage": true}})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat request: %w", err)
	}

	url := baseURL + "/chat/completions"

	maxAttempts := 3
	if ctx.Value(retryOwnerKey{}) == true {
		maxAttempts = 1
	}
	var resp *http.Response
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("failed to create http request: %w", err)
		}

		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}

		resp, err = c.clientForCompletion(ctx).Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("http request failed: %w", err)
			if attempt < maxAttempts && isRetryableError(err, 0) {
				backoff := time.Duration(1<<(attempt-1)) * time.Second
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, lastErr
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			lastErr = completionHTTPError(resp, errBody)
			if attempt < maxAttempts && isRetryableError(nil, resp.StatusCode) {
				backoff := time.Duration(1<<(attempt-1)) * time.Second
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, lastErr
		}

		// Success connection
		break
	}

	if resp == nil {
		return nil, lastErr
	}
	defer resp.Body.Close()
	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		var result ChatResponse
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return nil, fmt.Errorf("decode completion response: %w", err)
		}
		return &result, nil
	}

	// Read SSE lines
	reader := bufio.NewReader(resp.Body)
	var finalContent strings.Builder
	var finishReason string
	var usage Usage
	toolCallsMap := make(map[int]*ToolCall)

	for {
		line, err := reader.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
			if errors.Is(err, io.EOF) {
				if finishReason == "" {
					return nil, io.ErrUnexpectedEOF
				}
				break
			}
			return nil, fmt.Errorf("stream read error: %w", err)
		}

		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") {
			continue // comment or empty ping
		}

		data, found := strings.CutPrefix(line, "data:")
		if !found {
			continue
		}

		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}

		var chunk StreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}

		if chunk.Usage != nil {
			usage = *chunk.Usage
		}

		if len(chunk.Choices) > 0 {
			choice := chunk.Choices[0]
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}

			if choice.Delta.Content != "" {
				finalContent.WriteString(choice.Delta.Content)
			}

			mergeStreamToolCalls(toolCallsMap, choice.Delta.ToolCalls)
		}

		if onChunk != nil {
			if err := onChunk(&chunk); err != nil {
				return nil, err
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return &ChatResponse{
		Model: req.Model,
		Choices: []Choice{
			{
				Message: Message{
					Role:      RoleAssistant,
					Content:   finalContent.String(),
					ToolCalls: orderedStreamToolCalls(toolCallsMap),
				},
				FinishReason: finishReason,
			},
		},
		Usage: usage,
	}, nil
}

// ListModels queries the provider's /models endpoint and returns a sorted list of model IDs
func (c *RouterClient) ListModels(ctx context.Context) ([]string, error) {
	return c.listModels(ctx, "/models")
}

// ListEmbeddingModels prefers a capability-specific catalog when the router provides one.
func (c *RouterClient) ListEmbeddingModels(ctx context.Context) ([]string, error) {
	if models, err := c.listModels(ctx, "/models/embedding"); err == nil && len(models) > 0 {
		return models, nil
	}
	return c.ListModels(ctx)
}

func (c *RouterClient) listModels(ctx context.Context, path string) ([]string, error) {
	c.mu.RLock()
	baseURL := c.baseURL
	apiKey := c.apiKey
	c.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create list models request: %w", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to query models endpoint: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("models endpoint returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	// Resilient JSON decoding: handles OpenAI data:[{id:"..."}], models:[{id:"..."}], or string slices
	var objResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	_ = json.Unmarshal(bodyBytes, &objResp)

	var models []string
	seen := make(map[string]bool)
	for _, item := range objResp.Data {
		id := strings.TrimSpace(item.ID)
		if id != "" && !seen[id] {
			seen[id] = true
			models = append(models, id)
		}
	}
	for _, item := range objResp.Models {
		id := strings.TrimSpace(item.ID)
		if id != "" && !seen[id] {
			seen[id] = true
			models = append(models, id)
		}
	}

	// Fallback for string arrays (e.g. data: ["model1", "model2"])
	if len(models) == 0 {
		var strList struct {
			Data   []string `json:"data"`
			Models []string `json:"models"`
		}
		_ = json.Unmarshal(bodyBytes, &strList)
		for _, s := range append(strList.Data, strList.Models...) {
			s = strings.TrimSpace(s)
			if s != "" && !seen[s] {
				seen[s] = true
				models = append(models, s)
			}
		}
	}

	sort.Strings(models)
	return models, nil
}
