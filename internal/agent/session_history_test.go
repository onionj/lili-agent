package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestSessionHistoryToolSearchAndReadRequireSharedAccess(t *testing.T) {
	ag, _ := setupTestAgent(t, nil)
	store := ag.GetSessionStore()
	tool := tools.NewSessionHistoryTool(store)
	ctx := context.Background()
	const topic = "tg:-42:topic:7"
	const sibling = "tg:-42:topic:8"
	const unrelated = "tg:-421:topic:7"
	add := func(id, role, content string, calls ...llm.ToolCall) {
		t.Helper()
		require.NoError(t, store.AddMessage(ctx, id, llm.Message{Role: role, Content: content, ToolCalls: calls}))
	}
	add(topic, "user", "نسخهٔ اصلی")
	add(topic, "assistant", "پاسخ نهایی")
	add(topic, "system", "internal rules")
	add(topic, "assistant", "internal call", llm.ToolCall{ID: "call"})
	add(topic, "tool", "private payload")
	add(sibling, "user", "نسخهٔ دوم")
	add(unrelated, "user", "نسخهٔ خصوصی")
	add("web-other", "user", "نسخهٔ وب")

	execute := func(ctx context.Context, args string) string {
		t.Helper()
		result, err := tool.Execute(ctx, json.RawMessage(args))
		require.NoError(t, err)
		data, err := json.Marshal(result)
		require.NoError(t, err)
		return string(data)
	}
	_, err := tool.Execute(ctx, json.RawMessage(`{"action":"list"}`))
	require.Error(t, err)
	shared := tools.WithSharedSessions(ctx)
	list := execute(shared, `{"action":"list","query":"نسخه"}`)
	require.Contains(t, list, topic)
	require.Contains(t, list, sibling)
	require.Contains(t, list, unrelated)
	require.Contains(t, list, "web-other")
	require.NotContains(t, execute(shared, `{"action":"list","query":"private payload"}`), topic)

	latest := execute(shared, `{"action":"read","session_id":"tg:-42:topic:7","limit":1}`)
	require.Contains(t, latest, "پاسخ نهایی")
	require.Contains(t, latest, `"next_offset":1`)
	older := execute(shared, `{"action":"read","session_id":"tg:-42:topic:7","offset":1}`)
	require.Contains(t, older, "نسخهٔ اصلی")
	require.NotContains(t, older, "internal")
	require.NotContains(t, older, "private payload")

	require.Contains(t, execute(shared, `{"action":"read","session_id":"tg:-421:topic:7"}`), "نسخهٔ خصوصی")
	add("web-other", "assistant", strings.Repeat("الف", 2000))
	require.Contains(t, execute(shared, `{"action":"read","session_id":"web-other"}`), `"truncated":true`)

	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"read","session_id":"web-other"}`))
	require.Error(t, err)
}

func TestSessionHistoryFindsMessageAndReadsNeighbors(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := tools.WithSharedSessions(t.Context())
	store := ag.GetSessionStore()
	add := func(session, role, content string) {
		t.Helper()
		require.NoError(t, store.AddMessage(ctx, session, llm.Message{Role: role, Content: content}))
	}
	add("first", "user", "Before the match")
	add("first", "tool", "كليد payload must stay hidden")
	add("first", "assistant", "كليد اين سرور را عوض کردیم")
	add("first", "user", "After the match")
	add("other", "user", "کلید این لپتاپ قدیمی است")
	tool := tools.NewSessionHistoryTool(store)
	_, err := tool.Execute(t.Context(), json.RawMessage(`{"action":"search","query":"کلید"}`))
	require.Error(t, err)
	search, err := tool.Execute(ctx, json.RawMessage(`{"action":"search","query":"کلید این","session_id":"first"}`))
	require.NoError(t, err)
	result, err := json.Marshal(search)
	require.NoError(t, err)
	require.Contains(t, string(result), "سرور")
	require.NotContains(t, string(result), "payload")
	require.NotContains(t, string(result), "لپتاپ")
	var page struct {
		Matches []struct {
			MessageID string `json:"message_id"`
		}
	}
	require.NoError(t, json.Unmarshal(result, &page))
	require.Len(t, page.Matches, 1)
	args, err := json.Marshal(map[string]any{"action": "around", "session_id": "first", "message_id": page.Matches[0].MessageID, "before": 1, "after": 1})
	require.NoError(t, err)
	window, err := tool.Execute(ctx, args)
	require.NoError(t, err)
	result, err = json.Marshal(window)
	require.NoError(t, err)
	require.Contains(t, string(result), "Before the match")
	require.Contains(t, string(result), "After the match")
	require.Contains(t, string(result), `"message_number":2`)
	require.Contains(t, string(result), `"created_at":`)
	require.NotContains(t, string(result), "payload")
	require.NoError(t, store.ClearSession(ctx, "first"))
	resultAny, err := tool.Execute(ctx, json.RawMessage(`{"action":"search","query":"کلید"}`))
	require.NoError(t, err)
	result, err = json.Marshal(resultAny)
	require.NoError(t, err)
	require.NotContains(t, string(result), "سرور")
	require.Contains(t, string(result), "لپتاپ")
	require.NoError(t, store.AddMessage(ctx, "other", llm.Message{Role: llm.RoleUser,
		Content: strings.Repeat("آ", 1400) + " نشانه‌یاب"}))
	hits, err := store.SearchSessionMessages(ctx, "نشانه یاب", "", 5)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.LessOrEqual(t, len([]rune(hits[0].Snippet)), historySnippetChars)
	require.Contains(t, hits[0].Snippet, "نشانه یاب")
	messages, err := store.ReadSessionWindow(ctx, "other", hits[0].MessageID, 0, 0)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.True(t, messages[0].Truncated)
	require.LessOrEqual(t, len(messages[0].Content), 512)
	var restored string
	offset := 0
	for {
		args, err := json.Marshal(map[string]any{"action": "read", "session_id": "other", "message_id": hits[0].MessageID, "offset": offset})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, args)
		require.NoError(t, err)
		page := result.(map[string]any)
		require.Contains(t, page, "created_at")
		restored += page["content"].(string)
		next, ok := page["next_offset"].(int)
		if !ok {
			break
		}
		require.Greater(t, next, offset)
		offset = next
	}
	require.Equal(t, strings.Repeat("آ", 1400)+" نشانه‌یاب", restored)
}

func TestSavedFactLinksToTheUserMessage(t *testing.T) {
	const chat = "pioneer"
	const input = "The internal build is called Larkspur."
	const fact = "Internal build codename is Larkspur."
	toolCall := llm.ToolCall{ID: "save-fact", Type: "function"}
	toolCall.Function.Name = "save_memory"
	toolCall.Function.Arguments = `{"action":"save","fact":"Internal build codename is Larkspur."}`
	ag, db := setupTestAgent(t, []*llm.ChatResponse{
		{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{toolCall}}}}},
		testReviewResponse("Saved."),
	})
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := tools.WithSharedSessions(t.Context())
	ag.toolsRegistry.Register(tools.NewMemoryTool(ag.memoryManager))
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, chat, "Build chat"))
	require.NoError(t, ag.sessionStore.AddMessage(ctx, chat, llm.Message{Role: llm.RoleAssistant, Content: "What is the codename?"}))
	_, err := ag.Process(ctx, chat, input)
	require.NoError(t, err)

	facts, err := ag.memoryManager.SearchItems(ctx, "Larkspur")
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, fact, facts[0].Content)
	require.Equal(t, chat, facts[0].SourceSession)
	require.Equal(t, 2, facts[0].SourceMessageNumber)
	require.NotEmpty(t, facts[0].SourceMessageID)

	window, err := ag.sessionStore.ReadSessionWindow(ctx, chat, facts[0].SourceMessageID, 1, 1)
	require.NoError(t, err)
	require.Len(t, window, 3)
	require.Equal(t, "What is the codename?", window[0].Content)
	require.Equal(t, input, window[1].Content)
	require.Equal(t, "Saved.", window[2].Content)
	result, err := tools.NewMemoryTool(ag.memoryManager).Execute(ctx, json.RawMessage(`{"action":"search","query":"Larkspur"}`))
	require.NoError(t, err)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	var page struct {
		Items []struct {
			SourceMessageAt time.Time `json:"source_message_at"`
		}
	}
	require.NoError(t, json.Unmarshal(payload, &page))
	require.Len(t, page.Items, 1)
	require.True(t, window[1].CreatedAt.Equal(page.Items[0].SourceMessageAt))

	_, err = ag.sessionStore.ReadSessionWindow(ctx, "other-chat", facts[0].SourceMessageID, 1, 1)
	require.Error(t, err)

	require.NoError(t, ag.sessionStore.ClearSession(ctx, chat))
	item, err := ag.memoryManager.Item(ctx, facts[0].ID)
	require.NoError(t, err)
	require.Equal(t, fact, item.Content)
	require.Empty(t, item.SourceMessageID)
	require.Zero(t, item.SourceMessageNumber)
}

func TestSessionHistorySearchSkipsCurrentUserMessage(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := tools.WithSharedSessions(t.Context())
	store := ag.GetSessionStore()
	require.NoError(t, store.AddMessage(ctx, "older", llm.Message{Role: llm.RoleUser, Content: "Lantern is due Monday."}))
	current, err := store.appendMessage(ctx, "current", llm.Message{Role: llm.RoleUser, Content: "When is Lantern due?"})
	require.NoError(t, err)
	ctx = tools.WithCurrentUserMessage(ctx, current)
	result, err := tools.NewSessionHistoryTool(store).Execute(ctx, json.RawMessage(`{"action":"search","query":"Lantern"}`))
	require.NoError(t, err)
	matches := result.(map[string]any)["matches"].([]tools.SessionHistoryMatch)
	require.Len(t, matches, 1)
	require.Equal(t, "older", matches[0].SessionID)
	result, err = tools.NewSessionHistoryTool(store).Execute(ctx, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	sessions := result.(map[string]any)["sessions"].([]tools.SessionHistorySummary)
	require.Equal(t, []tools.SessionHistorySummary{{ID: "older"}}, sessions)
	result, err = tools.NewSessionHistoryTool(store).Execute(ctx, json.RawMessage(`{"action":"read","session_id":"current"}`))
	require.NoError(t, err)
	require.Empty(t, result.(map[string]any)["messages"])
	_, err = tools.NewSessionHistoryTool(store).Execute(ctx, json.RawMessage(`{"action":"search","query":"Lantern","limit":20}`))
	require.NoError(t, err, "the shared pagination limit is accepted and clamped for search")
}

func TestClearingLegacyConversationKeepsItInList(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := t.Context()
	store := ag.GetSessionStore()
	require.NoError(t, store.AddMessage(ctx, "tg:123", llm.Message{Role: llm.RoleUser, Content: "fixture"}))
	require.NoError(t, store.ClearSession(ctx, "tg:123"))
	sessions, err := store.ListSessions(ctx)
	require.NoError(t, err)
	require.Contains(t, sessions, SessionSummary{ID: "tg:123", LastActive: sessions[len(sessions)-1].LastActive})
}
