package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestPinnedMemoriesRefreshOnNextIdleTurn(t *testing.T) {
	answer := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "ok"}}}}
	toolCall := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{
		Role: llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{
			ID: "test-tool", Type: "function",
			Function: llm.ToolCallFunction{Name: "example_tool", Arguments: "{}"},
		}},
	}}}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{toolCall, answer, answer, answer, answer, answer, answer, answer, answer, answer})
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	const session, other = "chat", "other"
	const before, after, second = "Preferred format is Markdown.", "Preferred format is HTML.", "Preferred line width is 80."
	for _, id := range []string{session, other} {
		require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, id, id))
	}
	pin, err := ag.memoryManager.SaveNew(ctx, before)
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, pin.ID, true))
	require.NoError(t, ag.memoryManager.Save(ctx, "Ordinary fact about calendar preferences."))

	_, err = ag.ProcessStream(ctx, session, "Calendar report please", func(ev AgentEvent) error {
		if ev.Type == EventToolCall {
			require.NoError(t, ag.memoryManager.Update(ctx, pin.ID, after))
			refreshCtx, cancel := context.WithTimeout(WithInterruptingTurn(ctx), 20*time.Millisecond)
			defer cancel()
			// The explicit command must wait without canceling or refreshing this turn.
			require.ErrorIs(t, ag.RefreshSessionPinnedMemory(refreshCtx, session), context.DeadlineExceeded)
		}
		return nil
	})
	require.NoError(t, err)
	_, err = ag.Process(ctx, session, "Keep going")
	require.NoError(t, err)
	_, err = ag.Process(ctx, other, "New conversation")
	require.NoError(t, err)
	newPin, err := ag.memoryManager.SaveNew(ctx, second)
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, newPin.ID, true))

	idleSince := time.Now().Add(-2 * time.Hour).UnixMilli()
	age := func(session string) {
		t.Helper()
		_, err := db.Exec(`UPDATE agent_session_memory_snapshots SET last_user_activity_ms=? WHERE session_id=?`, idleSince, session)
		require.NoError(t, err)
	}
	age(session)
	withConversation := scheduler.WithRunContext(ctx, scheduler.RunContext{Conversation: true})
	_, err = ag.ProcessScheduledTask(withConversation, session, "Run the schedule")
	require.NoError(t, err)
	var activity int64
	require.NoError(t, db.QueryRow(`SELECT last_user_activity_ms FROM agent_session_memory_snapshots WHERE session_id=?`, session).Scan(&activity))
	require.Equal(t, idleSince, activity)
	_, err = ag.Process(ctx, session, "Now continue")
	require.NoError(t, err)
	_, err = ag.Process(ctx, other, "Continue the other chat")
	require.NoError(t, err)

	// The effective ordered list is unchanged even if we temporarily unpin and repin.
	require.NoError(t, ag.memoryManager.SetPinned(ctx, newPin.ID, false))
	require.NoError(t, ag.memoryManager.SetPinned(ctx, newPin.ID, true))
	age(session)
	_, err = ag.Process(ctx, session, "One more after inactivity")
	require.NoError(t, err)
	require.NoError(t, ag.RefreshSessionPinnedMemory(ctx, other))
	_, err = ag.Process(ctx, other, "After asking for a refresh")
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, newPin.ID, false))
	require.NoError(t, ag.memoryManager.Delete(ctx, pin.ID))
	age(session)
	_, err = ag.Process(ctx, session, "Return after all pins were removed")
	require.NoError(t, err)

	client := ag.llmClient.(*mockLLMClient)
	client.mu.Lock()
	defer client.mu.Unlock()
	require.Len(t, client.requests, 10)
	for _, index := range []int{0, 1, 2} {
		require.Equal(t, client.requests[0].Messages[0], client.requests[index].Messages[0])
		require.Contains(t, client.requests[index].Messages[0].Content, before)
	}
	require.Contains(t, client.requests[4].Messages[1].Content, before)
	require.Equal(t, client.requests[3].Messages[0], client.requests[6].Messages[0])
	require.NotContains(t, client.requests[6].Messages[0].Content, second)
	refreshed := client.requests[5].Messages
	require.Equal(t, refreshed[0], client.requests[7].Messages[0])
	require.Equal(t, refreshed[0], client.requests[8].Messages[0])
	require.Contains(t, refreshed[0].Content, after)
	require.Contains(t, refreshed[0].Content, second)
	require.Less(t, strings.Index(refreshed[0].Content, after), strings.Index(refreshed[0].Content, second))
	require.NotContains(t, client.requests[9].Messages[0].Content, after)
	require.NotContains(t, client.requests[9].Messages[0].Content, second)
	for i, req := range client.requests {
		for j, msg := range req.Messages {
			require.NotContains(t, msg.Content, "Ordinary fact about calendar preferences.")
			if j > 0 && i != 4 {
				require.NotContains(t, msg.Content, before)
				require.NotContains(t, msg.Content, after)
				require.NotContains(t, msg.Content, second)
			}
		}
	}
}

func TestPinnedMemoryRefreshAfterCompactionAndAgentRestart(t *testing.T) {
	answer := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "ok"}}}}
	summary := &llm.ChatResponse{Choices: []llm.Choice{{Message: llm.Message{Role: llm.RoleAssistant, Content: "Earlier discussion summary."}}}}
	ag, db := setupTestAgent(t, []*llm.ChatResponse{answer, answer, answer, summary})
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	const session = "restarted"
	const before, after = "Prefers UTC.", "Prefers local time."
	require.NoError(t, ag.sessionStore.SetSessionTitle(ctx, session, session))
	pin, err := ag.memoryManager.SaveNew(ctx, before)
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.SetPinned(ctx, pin.ID, true))
	for _, text := range []string{"first", "second", "third"} {
		_, err := ag.Process(ctx, session, text)
		require.NoError(t, err)
	}
	const idle = 20 * time.Minute
	olderActivity := time.Now().Add(-30 * time.Minute).UnixMilli()
	_, err = db.Exec(`UPDATE agent_session_memory_snapshots SET last_user_activity_ms=? WHERE session_id=?`, olderActivity, session)
	require.NoError(t, err)
	require.NoError(t, ag.memoryManager.Update(ctx, pin.ID, after))
	compacted, err := ag.CompressSession(ctx, session)
	require.NoError(t, err)
	require.Equal(t, "Earlier discussion summary.", compacted)

	// A new agent instance gets both the saved pins and idle age from SQLite.
	client := &mockLLMClient{responses: []*llm.ChatResponse{answer, answer}}
	restarted := NewAgent(client, ag.toolsRegistry, ag.promptManager, ag.memoryManager, ag.sessionStore, ag.logger, AgentConfig{PinnedMemoryRefreshIdle: idle})
	_, err = restarted.Process(WithMidTurnFollowup(ctx), session, "This input steered the previous run")
	require.NoError(t, err)
	require.Contains(t, client.requests[0].Messages[0].Content, before)
	require.Contains(t, client.requests[0].Messages[1].Content, "Earlier discussion summary.")

	var completed int64
	require.NoError(t, db.QueryRow(`SELECT last_user_activity_ms FROM agent_session_memory_snapshots WHERE session_id=?`, session).Scan(&completed))
	require.Greater(t, completed, olderActivity)
	_, err = db.Exec(`UPDATE agent_session_memory_snapshots SET last_user_activity_ms=? WHERE session_id=?`, olderActivity, session)
	require.NoError(t, err)
	_, err = restarted.Process(ctx, session, "A new turn after inactivity")
	require.NoError(t, err)
	require.Contains(t, client.requests[1].Messages[0].Content, after)
	require.Contains(t, client.requests[1].Messages[1].Content, "Earlier discussion summary.")
	for _, msg := range client.requests[1].Messages[1:] {
		require.NotContains(t, msg.Content, before)
		require.NotContains(t, msg.Content, after)
	}
}
