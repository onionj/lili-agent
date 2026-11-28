package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/onionj/lili-agent/pkg/llm"
)

// Tool represents an executable tool callable by the agent
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args json.RawMessage) (any, error)
}

// Registry manages available tools
type Registry struct {
	mu               sync.RWMutex
	tools            map[string]Tool
	activeExecutions atomic.Int64
}

func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

func (r *Registry) Register(tool Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[tool.Name()] = tool
}

func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, exists := r.tools[name]
	return tool, exists
}

func (r *Registry) Definitions() []llm.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()

	defs := make([]llm.ToolDefinition, 0, len(r.tools))
	for _, tool := range r.tools {
		defs = append(defs, llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        tool.Name(),
				Description: tool.Description(),
				Parameters:  tool.Parameters(),
			},
		})
	}
	slices.SortFunc(defs, func(a, b llm.ToolDefinition) int {
		return cmp.Compare(a.Function.Name, b.Function.Name)
	})
	return defs
}

// ActiveExecutions reports tool calls that are still running.
func (r *Registry) ActiveExecutions() int64 {
	return r.activeExecutions.Load()
}

// Execute executes a requested tool call
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage) (any, error) {
	tool, exists := r.Get(name)
	if !exists {
		return nil, fmt.Errorf("tool '%s' not found", name)
	}
	r.activeExecutions.Add(1)
	defer r.activeExecutions.Add(-1)
	return tool.Execute(ctx, args)
}

// SmartTruncate preserves the beginning (e.g. 1500 chars) and the end (e.g. 2500 chars)
// of large outputs so that both headers and trailing errors/results remain visible to the agent.
// This matches the smart middle-truncation behavior used in Muse and production agent environments.
func SmartTruncate(text string, maxChars int) string {
	if len(text) <= maxChars || maxChars <= 100 {
		return text
	}
	headChars := maxChars * 3 / 8
	tailChars := maxChars - headChars - 50
	if tailChars <= 0 {
		headChars = maxChars / 2
		tailChars = maxChars / 2
	}
	omitted := len(text) - (headChars + tailChars)
	return fmt.Sprintf("%s\n\n... [Truncated %d characters] ...\n\n%s",
		text[:headChars], omitted, text[len(text)-tailChars:])
}
