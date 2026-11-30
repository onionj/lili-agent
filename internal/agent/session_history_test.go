package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestSessionHistoryToolSearchReadAndScope(t *testing.T) {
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
	telegram := tools.WithTelegramSessionHistory(ctx, -42)
	list := execute(telegram, `{"action":"list","query":"نسخه"}`)
	require.Contains(t, list, topic)
	require.Contains(t, list, sibling)
	require.NotContains(t, list, unrelated)
	require.NotContains(t, list, "web-other")
	require.NotContains(t, execute(telegram, `{"action":"list","query":"private payload"}`), topic)

	latest := execute(telegram, `{"action":"read","session_id":"tg:-42:topic:7","limit":1}`)
	require.Contains(t, latest, "پاسخ نهایی")
	require.Contains(t, latest, `"next_offset":1`)
	older := execute(telegram, `{"action":"read","session_id":"tg:-42:topic:7","offset":1}`)
	require.Contains(t, older, "نسخهٔ اصلی")
	require.NotContains(t, older, "internal")
	require.NotContains(t, older, "private payload")

	_, err = tool.Execute(telegram, json.RawMessage(`{"action":"read","session_id":"tg:-421:topic:7"}`))
	require.Error(t, err)
	admin := tools.WithAdminSessionHistory(ctx, "web-default")
	require.Contains(t, execute(admin, `{"action":"list","query":"نسخه"}`), unrelated)
	add("web-other", "assistant", strings.Repeat("الف", 2000))
	require.Contains(t, execute(admin, `{"action":"read","session_id":"web-other"}`), `"truncated":true`)

	_, err = tool.Execute(tools.WithAdminSessionHistory(ctx, topic), json.RawMessage(`{"action":"read","session_id":"web-other"}`))
	require.Error(t, err)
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
