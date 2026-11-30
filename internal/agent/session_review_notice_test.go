package agent

import (
	"context"
	"database/sql"
	"testing"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestReviewNoticeIsVisibleOnlyInTheTranscript(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	store, err := NewSessionStore(db)
	require.NoError(t, err)
	ctx := context.Background()
	const sessionID = "review-notice"
	const notice = "**Background review**\n\nUpdated a reusable skill."
	for _, message := range []llm.Message{
		{Role: llm.RoleUser, Content: "First question"},
		{Role: llm.RoleAssistant, Content: "First reply"},
	} {
		require.NoError(t, store.AddMessage(ctx, sessionID, message))
	}

	tokensBefore, err := store.GetSessionEstimatedTokens(ctx, sessionID)
	require.NoError(t, err)
	require.NoError(t, store.SaveReviewNotice(ctx, sessionID, notice))
	tokensAfter, err := store.GetSessionEstimatedTokens(ctx, sessionID)
	require.NoError(t, err)
	require.Equal(t, tokensBefore, tokensAfter)

	history, err := store.GetHistory(ctx, sessionID, 1)
	require.NoError(t, err)
	require.Equal(t, []llm.Message{{Role: RoleReviewNotice, Content: notice}}, history)
	modelHistory, err := store.GetModelHistory(ctx, sessionID, 1)
	require.NoError(t, err)
	require.Len(t, modelHistory, 2)
	require.Equal(t, "First reply", modelHistory[1].Content)
	promptHistory, err := store.getHistory(ctx, sessionID, 1, false)
	require.NoError(t, err)
	require.Equal(t, []llm.Message{{Role: llm.RoleAssistant, Content: "First reply"}}, promptHistory)
	toolHistory, err := store.ReadSessionHistory(ctx, sessionID, 10, 0)
	require.NoError(t, err)
	require.Len(t, toolHistory, 2)

	for _, content := range []string{"Second question", "Third question"} {
		require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleUser, Content: content}))
	}
	snapshot, err := store.snapshotForCompaction(ctx, sessionID)
	require.NoError(t, err)
	require.Contains(t, snapshot.transcript, "First reply")
	require.NotContains(t, snapshot.transcript, notice)
}

func TestReviewNoticeDoesNotRestoreClearedHistory(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	store, err := NewSessionStore(db)
	require.NoError(t, err)
	ctx := context.Background()
	const sessionID = "cleared-review-notice"
	require.NoError(t, store.AddMessage(ctx, sessionID, llm.Message{Role: llm.RoleUser, Content: "Find the result."}))
	require.NoError(t, store.ClearSession(ctx, sessionID))

	require.ErrorIs(t, store.SaveReviewNotice(ctx, sessionID, "Background review complete."), sql.ErrNoRows)
	history, err := store.GetHistory(ctx, sessionID, 1)
	require.NoError(t, err)
	require.Empty(t, history)
}
