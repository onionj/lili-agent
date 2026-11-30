package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestSessionCalendarAndModelPrefixStayFixed(t *testing.T) {
	created := time.Date(2026, 3, 20, 21, 0, 0, 0, time.UTC)
	nextDay := created.Add(25 * time.Hour)
	cases := []struct {
		name, start, switchTo, date, later, prefix string
	}{
		{"Persian to English", "fa-IR", "en", "۱۴۰۵/۰۱/۰۱", "[۱۴۰۵/۰۱/۰۲ ۰۱:۳۰ Asia/Tehran (UTC+03:30)] ", `^\[[۰-۹/]+ [۰-۹:]+ Asia/Tehran \(UTC\+03:30\)\] `},
		{"English to Persian", "en", "fa", "2026-03-20", "[2026-03-21 22:00 UTC] ", `^\[[0-9-]+ [0-9:]+ UTC\] `},
		{"Other locale", "ar", "fa", "2026-03-20", "[2026-03-21 22:00 UTC] ", `^\[[0-9-]+ [0-9:]+ UTC\] `},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			response := &llm.ChatResponse{Choices: []llm.Choice{
				{Message: llm.Message{Role: llm.RoleAssistant, Content: "ok"}},
			}}
			ag, db := setupTestAgent(t, []*llm.ChatResponse{response, response})
			defer db.Close()
			db.SetMaxOpenConns(1)
			store := ag.GetSessionStore()
			const id = "calendar-fixture"

			// A preview cannot choose the language for an unstarted session.
			preview, err := store.promptEnvironment(ctx, id, tc.switchTo, created, false)
			require.NoError(t, err)
			require.Equal(t, tc.switchTo, preview.Language)
			initial, err := store.promptEnvironment(ctx, id, tc.start, created, true)
			require.NoError(t, err)
			reopened, err := NewSessionStore(db)
			require.NoError(t, err)
			later, err := reopened.promptEnvironment(ctx, id, tc.switchTo, nextDay, true)
			require.NoError(t, err)
			require.Equal(t, initial, later)
			require.Equal(t, tc.later, later.MessageTimePrefix(nextDay))
			require.NoError(t, store.SetSessionTitle(ctx, id, "Calendar fixture"))

			_, err = ag.Process(WithSessionLanguage(ctx, tc.start), id, "می‌روم")
			require.NoError(t, err)
			ag.UpdateConfig(AgentConfig{DefaultLanguage: tc.switchTo})
			_, err = ag.Process(WithSessionLanguage(ctx, tc.switchTo), id, "Follow-up")
			require.NoError(t, err)
			requests := ag.llmClient.(*mockLLMClient).requests
			first, second := requests[0].Messages, requests[1].Messages
			require.Contains(t, first[0].Content, tc.date)
			require.Equal(t, first, second[:len(first)])
			require.Regexp(t, tc.prefix, first[1].Content)
			require.True(t, strings.HasSuffix(first[1].Content, "می‌روم"))
			require.Regexp(t, tc.prefix, second[len(second)-1].Content)

			inspected, err := ag.InspectSessionPrompt(WithSessionLanguage(ctx, tc.switchTo), id, "Preview")
			require.NoError(t, err)
			require.Equal(t, second, inspected.RawMessages[:len(second)])
			require.Regexp(t, tc.prefix, inspected.RawMessages[len(inspected.RawMessages)-1].Content)

			require.NoError(t, store.ClearSession(ctx, id))
			cleared, err := store.promptEnvironment(ctx, id, tc.switchTo, nextDay, false)
			require.NoError(t, err)
			require.Equal(t, initial, cleared)
			require.NoError(t, store.DeleteSession(ctx, id))
			deleted, err := store.promptEnvironment(ctx, id, tc.switchTo, nextDay, false)
			require.NoError(t, err)
			require.Equal(t, tc.switchTo, deleted.Language)
			require.True(t, nextDay.Equal(deleted.CreatedAt))
		})
	}
}

func TestExistingConversationKeepsStoredTimestampAndUsesOriginalCreationDate(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	ctx := t.Context()
	store := ag.GetSessionStore()
	const id = "legacy"
	const originalPrefix = "[۱۴۰۴/۰۵/۲۱ ۱۲:۳۴] "
	require.NoError(t, store.AddMessage(ctx, id, llm.Message{Role: llm.RoleUser, Content: "Hello", ModelPrefix: originalPrefix}))
	created := time.Date(2025, 8, 12, 8, 0, 0, 0, time.UTC)
	_, err := db.ExecContext(ctx, "UPDATE agent_chat_messages SET created_at = ? WHERE session_id = ?", created, id)
	require.NoError(t, err)
	env, err := store.promptEnvironment(ctx, id, "en", time.Now(), true)
	require.NoError(t, err)
	require.True(t, created.Equal(env.CreatedAt))
	result, err := ag.InspectSessionPrompt(ctx, id, "")
	require.NoError(t, err)
	require.Contains(t, result.RawMessages[0].Content, "2025-08-12")
	require.Equal(t, originalPrefix+"Hello", result.RawMessages[1].Content)
}
