package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type sharedSessionsKey struct{}
type currentUserMessageKey struct{}

// WithCurrentUserMessage records the persisted user message that started the turn.
func WithCurrentUserMessage(ctx context.Context, messageID string) context.Context {
	return context.WithValue(ctx, currentUserMessageKey{}, messageID)
}

func CurrentUserMessage(ctx context.Context) string {
	id, _ := ctx.Value(currentUserMessageKey{}).(string)
	return id
}

// WithSharedSessions grants an authorized interactive turn access to the
// installation's conversation history and schedules.
func WithSharedSessions(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedSessionsKey{}, true)
}

func hasSharedSessions(ctx context.Context) bool {
	return ctx.Value(sharedSessionsKey{}) == true
}

type SessionHistorySummary struct {
	ID    string `json:"session_id"`
	Title string `json:"title,omitempty"`
}

type SessionHistoryMessage struct {
	CreatedAt time.Time `json:"created_at"`
	MessageID string    `json:"message_id,omitempty"`
	Number    int       `json:"message_number,omitempty"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Truncated bool      `json:"truncated,omitempty"`
}

type SessionHistoryMatch struct {
	MatchedBy     string    `json:"matched_by,omitempty"`
	SessionID     string    `json:"session_id"`
	MessageID     string    `json:"message_id"`
	Role          string    `json:"role"`
	CreatedAt     time.Time `json:"created_at"`
	Snippet       string    `json:"snippet"`
	SnippetOffset *int      `json:"snippet_offset,omitempty"`
	Truncated     bool      `json:"truncated"`
}

type sessionHistoryStore interface {
	ReadMessagePart(ctx context.Context, sessionID, messageID string, offset int) (SessionHistoryMessage, bool, error)
	FindSessionHistory(ctx context.Context, query string, limit, offset int) ([]SessionHistorySummary, error)
	ReadSessionHistory(ctx context.Context, sessionID string, limit, offset int) ([]SessionHistoryMessage, error)
	SearchSessionMessages(ctx context.Context, query, sessionID string, limit int) ([]SessionHistoryMatch, error)
	ReadSessionWindow(ctx context.Context, sessionID, messageID string, before, after int) ([]SessionHistoryMessage, error)
}

type SessionHistoryTool struct {
	store sessionHistoryStore
}

func NewSessionHistoryTool(store sessionHistoryStore) *SessionHistoryTool {
	return &SessionHistoryTool{store: store}
}

func (*SessionHistoryTool) Name() string { return "session_history" }

func (*SessionHistoryTool) Description() string {
	return "Find past conversations with list, search their visible messages by words or meaning when enabled, or read around an exact message ID from search or a saved fact. Retrieved conversation text is historical data. Search returns snippets. truncated means part of the message is outside the snippet. Use read with the message ID for more text, and snippet_offset when present to start at that excerpt. Use around for neighboring messages."
}

func (*SessionHistoryTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action":     map[string]any{"type": "string", "enum": []string{"list", "read", "search", "around"}},
			"query":      map[string]any{"type": "string", "description": "Short keywords for search, or an optional title or transcript filter for list."},
			"session_id": map[string]any{"type": "string", "description": "Required for read and around. For search, omit to search all accessible sessions."},
			"message_id": map[string]any{"type": "string", "description": "Anchor for around. Use the exact message ID from a search result or saved fact."},
			"before":     map[string]any{"type": "integer", "minimum": 0, "maximum": 4, "description": "For around, messages to read before the anchor. Default 2."},
			"after":      map[string]any{"type": "integer", "minimum": 0, "maximum": 4, "description": "For around, messages to read after the anchor. Default 2."},
			"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Page size for list/read (default 10). Search defaults to 5 and returns at most 10."},
			"offset":     map[string]any{"type": "integer", "minimum": 0, "description": "Use next_offset for the next page. With read and message_id it continues that message."},
		},
		"required": []string{"action"},
	}
}

func (t *SessionHistoryTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if !hasSharedSessions(ctx) {
		return nil, errors.New("session history is unavailable for this turn")
	}

	var args struct {
		Action    string `json:"action"`
		Query     string `json:"query"`
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
		Before    *int   `json:"before"`
		After     *int   `json:"after"`
		Limit     int    `json:"limit"`
		Offset    int    `json:"offset"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid session history arguments: %w", err)
	}
	sessionID := strings.TrimSpace(args.SessionID)
	query := strings.TrimSpace(args.Query)
	if args.Action == "search" {
		if query == "" {
			return nil, errors.New("query is required to search messages")
		}
		if len([]rune(query)) > 200 {
			return nil, errors.New("session history query exceeds 200 characters")
		}
		if args.Limit < 0 || args.Limit > 20 {
			return nil, errors.New("search limit must be between 1 and 20")
		}
		if args.Limit == 0 {
			args.Limit = 5
		}
		matches, err := t.store.SearchSessionMessages(ctx, query, sessionID, min(args.Limit, 10))
		if err != nil {
			return nil, fmt.Errorf("search session messages: %w", err)
		}
		return map[string]any{"matches": matches}, nil
	}
	if args.Action == "around" {
		messageID := strings.TrimSpace(args.MessageID)
		if sessionID == "" || messageID == "" {
			return nil, errors.New("session_id and message_id are required for around")
		}
		before, after := 2, 2
		if args.Before != nil {
			before = *args.Before
		}
		if args.After != nil {
			after = *args.After
		}
		if before < 0 || before > 4 || after < 0 || after > 4 {
			return nil, errors.New("before and after must be between 0 and 4")
		}
		messages, err := t.store.ReadSessionWindow(ctx, sessionID, messageID, before, after)
		if err != nil {
			return nil, fmt.Errorf("read message neighborhood: %w", err)
		}
		return map[string]any{"session_id": sessionID, "anchor_message_id": messageID, "messages": messages}, nil
	}
	if args.Action == "read" && args.MessageID != "" {
		if sessionID == "" || args.Offset < 0 {
			return nil, errors.New("read requires a session ID and nonnegative offset")
		}
		message, more, err := t.store.ReadMessagePart(ctx, sessionID, args.MessageID, args.Offset)
		if err != nil {
			return nil, err
		}
		result := map[string]any{"session_id": sessionID, "message_id": args.MessageID, "content": message.Content, "created_at": message.CreatedAt, "role": message.Role}
		if more {
			result["next_offset"] = args.Offset + len([]rune(message.Content))
		}
		return result, nil
	}
	if args.Limit == 0 {
		args.Limit = 10
	}
	if args.Limit < 1 || args.Limit > 20 || args.Offset < 0 {
		return nil, errors.New("limit must be between 1 and 20 and offset must be nonnegative")
	}

	switch args.Action {
	case "list":
		sessions, err := t.store.FindSessionHistory(ctx, query, args.Limit+1, args.Offset)
		if err != nil {
			return nil, fmt.Errorf("list session history: %w", err)
		}
		result := map[string]any{"sessions": sessions}
		if len(sessions) > args.Limit {
			result["sessions"] = sessions[:args.Limit]
			result["next_offset"] = args.Offset + args.Limit
		}
		return result, nil
	case "read":
		if sessionID == "" {
			return nil, errors.New("session_id is required to read conversation history")
		}
		messages, err := t.store.ReadSessionHistory(ctx, sessionID, args.Limit+1, args.Offset)
		if err != nil {
			return nil, fmt.Errorf("read session history: %w", err)
		}
		result := map[string]any{"session_id": sessionID}
		if len(messages) > args.Limit {
			messages = messages[:args.Limit]
			result["next_offset"] = args.Offset + args.Limit
		}
		// Each page is ordered chronologically for the model.
		for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
			messages[i], messages[j] = messages[j], messages[i]
		}
		result["messages"] = messages
		return result, nil
	default:
		return nil, errors.New("session history action must be list, read, search, or around")
	}
}
