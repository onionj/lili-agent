package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/onionj/lili-agent/internal/scheduler"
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
	// OnActivity runs when the first tool starts or the last tool finishes. Set at startup.
	OnActivity func()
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
	if name == "save_memory" {
		name = "manage_memory"
	}
	tool, exists := r.tools[name]
	return tool, exists
}

func (r *Registry) Definitions() []llm.ToolDefinition {
	return r.DefinitionsFor(nil)
}

func (r *Registry) DefinitionsFor(sets scheduler.Toolsets) []llm.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()

	defs := make([]llm.ToolDefinition, 0, len(r.tools))
	for _, tool := range r.tools {
		if !sets.Allows(tool.Name()) {
			continue
		}
		if optional, ok := tool.(interface{ Enabled() bool }); ok && !optional.Enabled() {
			continue
		}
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
	if !scheduler.RunContextFrom(ctx).EnabledToolsets.Allows(tool.Name()) {
		return nil, fmt.Errorf("tool %q is disabled for this schedule", name)
	}
	if r.activeExecutions.Add(1) == 1 && r.OnActivity != nil {
		r.OnActivity()
	}
	defer func() {
		if r.activeExecutions.Add(-1) == 0 && r.OnActivity != nil {
			r.OnActivity()
		}
	}()
	return tool.Execute(ctx, args)
}

// SmartTruncate keeps the beginning and end of large outputs within a byte budget.
func SmartTruncate(text string, maxBytes int) string {
	if len(text) <= maxBytes || maxBytes <= 100 {
		return text
	}
	headEnd := maxBytes * 3 / 8
	tailStart := len(text) - (maxBytes - headEnd - 50)
	for headEnd > 0 && !utf8.RuneStart(text[headEnd]) {
		headEnd--
	}
	for tailStart < len(text) && !utf8.RuneStart(text[tailStart]) {
		tailStart++
	}
	omitted := utf8.RuneCountInString(text[headEnd:tailStart])
	return fmt.Sprintf("%s\n\n... [Truncated %d characters] ...\n\n%s",
		text[:headEnd], omitted, text[tailStart:])
}
