package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestScheduledContextKeepsStablePrefixAndBoundsDynamicInput(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := context.Background()
	const sessionID = "web-fixture"
	store := ag.GetSessionStore()
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleUser, Content: "Old unrelated detail"}))
	for range 5 {
		require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleUser, Content: "Recent detail " + strings.Repeat("الف", 400)}))
	}
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: "⏰ Old scheduled delivery"}))
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: "New scheduled delivery\n\n⏰ Forecast"}))
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleTool, Content: "Internal output"}))
	require.NoError(t, ag.memoryManager.Save(ctx, "Unrelated global preference"))
	require.NoError(t, ag.memoryManager.Save(ctx, "Project codename is Cedar."))
	pin, err := ag.memoryManager.SaveNew(ctx, "The project uses UTC.")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, pin.ID, true))
	withContext := scheduler.WithRunContext(ctx, scheduler.RunContext{Conversation: true, PreviousResult: "Earlier result " + strings.Repeat("ب", 1200)})
	beforeFirstTurn, err := ag.scheduledMessages(withContext, sessionID, "Check the project")
	require.NoError(t, err)
	require.NotContains(t, beforeFirstTurn[1].Content, pin.Content)
	_, err = ag.memoryManager.FreezeSessionFacts(ctx, sessionID)
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.Update(ctx, pin.ID, "The project uses local time."))
	base, err := ag.scheduledMessages(ctx, sessionID, "Check the project")
	require.NoError(t, err)
	require.Len(t, base, 2)

	extended, err := ag.scheduledMessages(withContext, sessionID, "Check the project")
	require.NoError(t, err)
	require.Len(t, extended, 2)
	prefix, err := json.Marshal(base[0])
	require.NoError(t, err)
	extendedPrefix, err := json.Marshal(extended[0])
	require.NoError(t, err)
	require.Equal(t, prefix, extendedPrefix)
	require.True(t, strings.HasPrefix(extended[1].Content, "Check the project\n"))
	require.True(t, strings.HasPrefix(base[1].Content, "Check the project\n"))
	require.Contains(t, extended[1].Content, pin.Content)
	require.NotContains(t, base[1].Content, pin.Content)
	require.NotContains(t, extended[1].Content, "Project codename is Cedar.")
	require.NotContains(t, base[1].Content, "Project codename is Cedar.")
	require.Contains(t, extended[1].Content, "Recent detail")
	require.Contains(t, extended[1].Content, "Earlier result")
	require.NotContains(t, base[1].Content, "Recent detail")
	for _, msg := range extended {
		require.NotContains(t, msg.Content, "Old unrelated detail")
		require.NotContains(t, msg.Content, "Old scheduled delivery")
		require.NotContains(t, msg.Content, "New scheduled delivery")
		require.NotContains(t, msg.Content, "Internal output")
		require.NotContains(t, msg.Content, "Unrelated global preference")
	}
	firstDay := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	firstRun := ag.promptManager.AssembleScheduledMessages("Check the project", "previous A", nil, firstDay)
	nextRun := ag.promptManager.AssembleScheduledMessages("Check the project", "previous B", nil, firstDay.AddDate(0, 0, 1))
	require.Equal(t, firstRun[0], nextRun[0])
	require.NotEqual(t, firstRun[1], nextRun[1])
	require.True(t, strings.HasPrefix(firstRun[1].Content, "Check the project"))
	require.True(t, strings.HasPrefix(nextRun[1].Content, "Check the project"))
	// Compare actual serialized request inputs without giving the mock any cache hits.
	definitions := ag.toolsRegistry.Definitions()
	oldHistory, err := store.GetModelHistory(ctx, sessionID, 50)
	require.NoError(t, err)
	oldMemories, err := ag.memoryManager.List(ctx, 10)
	require.NoError(t, err)
	old := ag.promptManager.AssembleMessages("Check the project", oldMemories, oldHistory)
	size := func(messages []llm.Message) int {
		t.Helper()
		request, err := json.Marshal(llm.ChatRequest{Messages: messages, Tools: definitions})
		require.NoError(t, err)
		return len(request)
	}
	require.Less(t, size(base), size(old))
	t.Logf("serialized request bytes: previous=%d, isolated=%d, with context=%d", size(old), size(base), size(extended))
	require.LessOrEqual(t, len([]rune(extended[1].Content))-len([]rune(base[1].Content)), 2200)
}
