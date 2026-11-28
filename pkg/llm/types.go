package llm

import (
	"bytes"
	"context"
	"encoding/json"
)

// Role constants for chat messages
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

type Attachment struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Image bool   `json:"image,omitempty"`
}

// Message represents a single message in the chat conversation
type Message struct {
	ModelPrefix string       `json:"-"` // Stored separately from the visible user message.
	Role        string       `json:"role"`
	Content     string       `json:"content"`
	Name        string       `json:"name,omitempty"`
	ToolCallID  string       `json:"tool_call_id,omitempty"`
	ToolCalls   []ToolCall   `json:"tool_calls,omitempty"`
	Attachments []Attachment `json:"-"`
	ImageURLs   []string     `json:"-"`
}

// MarshalJSON keeps text-only requests in their original format.
func (m Message) MarshalJSON() ([]byte, error) {
	type wireMessage Message
	if len(m.ImageURLs) == 0 {
		return json.Marshal(wireMessage(m))
	}
	type imageURL struct {
		URL string `json:"url"`
	}
	type part struct {
		Type  string    `json:"type"`
		Text  string    `json:"text,omitempty"`
		Image *imageURL `json:"image_url,omitempty"`
	}
	parts := []part{{Type: "text", Text: m.Content}}
	for _, url := range m.ImageURLs {
		parts = append(parts, part{Type: "image_url", Image: &imageURL{URL: url}})
	}
	return json.Marshal(struct {
		wireMessage
		Content []part `json:"content"`
	}{wireMessage(m), parts})
}

// ToolCall represents a function call requested by the model
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"` // "function"
	Function ToolCallFunction `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolDefinition describes a tool available to the model (OpenAI function format)
type ToolDefinition struct {
	Type     string             `json:"type"` // "function"
	Function FunctionDefinition `json:"function"`
}

type FunctionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ChatRequest is the payload sent to the chat completions endpoint
type ChatRequest struct {
	Model       string           `json:"model"`
	Messages    []Message        `json:"messages"`
	Tools       []ToolDefinition `json:"tools,omitempty"`
	ToolChoice  any              `json:"tool_choice,omitempty"`
	Temperature *float64         `json:"temperature,omitempty"`
	MaxTokens   *int             `json:"max_tokens,omitempty"`
	Stream      bool             `json:"stream,omitempty"`
}

// PromptTokensDetails carries prompt caching metrics
type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
}

// Usage reflects token consumption
type Usage struct {
	PromptTokens        int                  `json:"prompt_tokens"`
	CompletionTokens    int                  `json:"completion_tokens"`
	TotalTokens         int                  `json:"total_tokens"`
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`
}

func (u *Usage) UnmarshalJSON(data []byte) error {
	type rawUsage Usage
	var r rawUsage
	if err := json.Unmarshal(data, &r); err == nil && (r.PromptTokens > 0 || r.TotalTokens > 0) {
		*u = Usage(r)
		return nil
	}
	// Fallback for non-standard formats (e.g. 9router's "prompttokens", "completiontokens")
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	getInt := func(keys ...string) int {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				if num, ok := v.(float64); ok {
					return int(num)
				}
			}
		}
		return 0
	}
	u.PromptTokens = getInt("prompt_tokens", "prompttokens")
	u.CompletionTokens = getInt("completion_tokens", "completiontokens")
	u.TotalTokens = getInt("total_tokens", "totaltokens")
	return nil
}

// Choice represents a completion candidate
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// ChatChoices supports both JSON array `[...]` and single object `{...}` formats from quirky routers
type ChatChoices []Choice

func (c *ChatChoices) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*c = nil
		return nil
	}
	if data[0] == '[' {
		type alias ChatChoices
		return json.Unmarshal(data, (*alias)(c))
	}
	if data[0] == '{' {
		var single Choice
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		*c = []Choice{single}
		return nil
	}
	return nil
}

// ChatResponse is the response returned by the completions endpoint
type ChatResponse struct {
	ID      string      `json:"id"`
	Model   string      `json:"model"`
	Choices ChatChoices `json:"choices"`
	Usage   Usage       `json:"usage"`
}

// StreamDelta represents an incremental chunk in streaming mode
type StreamDelta struct {
	Role             string           `json:"role,omitempty"`
	Content          string           `json:"content,omitempty"`
	Reasoning        string           `json:"reasoning,omitempty"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []StreamToolCall `json:"tool_calls,omitempty"`
}

type StreamToolCall struct {
	Index int `json:"index"`
	ToolCall
}

// StreamChoice is a chunk choice in streaming mode
type StreamChoice struct {
	Index        int         `json:"index"`
	Delta        StreamDelta `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

// StreamChoices supports both JSON array `[...]` and single object `{...}` formats from quirky routers
type StreamChoices []StreamChoice

func (s *StreamChoices) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*s = nil
		return nil
	}
	if data[0] == '[' {
		type alias StreamChoices
		return json.Unmarshal(data, (*alias)(s))
	}
	if data[0] == '{' {
		var single StreamChoice
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		*s = []StreamChoice{single}
		return nil
	}
	return nil
}

// StreamChunk represents a chunk emitted via Server-Sent Events
type StreamChunk struct {
	ID      string        `json:"id"`
	Model   string        `json:"model"`
	Choices StreamChoices `json:"choices"`
	Usage   *Usage        `json:"usage,omitempty"`
}

// Client defines the interface for calling an LLM provider
type Client interface {
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	ChatStream(ctx context.Context, req ChatRequest, onChunk func(chunk *StreamChunk) error) (*ChatResponse, error)
	ListModels(ctx context.Context) ([]string, error)
}
