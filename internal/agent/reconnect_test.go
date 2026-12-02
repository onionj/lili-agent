package agent

import (
	"context"
	"testing"
	"time"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/stretchr/testify/require"
)

func TestReconnectDelayAndPermanentFailure(t *testing.T) {
	for i, seconds := range []int{1, 2, 4, 8, 16, 30, 30} {
		require.Equal(t, time.Duration(seconds)*time.Second, reconnectDelay(i+1))
	}
	require.False(t, isTransientLLMError(&llm.HTTPError{Status: 401, Body: "network timeout"}))
	require.True(t, isTransientLLMError(&llm.HTTPError{Status: 503}))
	require.True(t, isTransientLLMError(context.DeadlineExceeded))
	require.False(t, isTransientLLMError(context.Canceled))
}

type retryOnceModel struct {
	mockLLMClient
	attempted bool
}

func (m *retryOnceModel) ChatStream(ctx context.Context, req llm.ChatRequest, cb func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	if !m.attempted {
		m.attempted = true
		return nil, &llm.HTTPError{Status: 503}
	}
	return testReviewResponse("Recovered"), nil
}
func TestRetryEmitsLifecycleOutsideTranscript(t *testing.T) {
	ag, db := setupTestAgent(t, nil)
	defer db.Close()
	db.SetMaxOpenConns(1)
	require.NoError(t, ag.sessionStore.SetSessionTitle(t.Context(), "retry", "retry"))
	ag.llmClient = &retryOnceModel{}
	var events []EventType
	var scheduled time.Time
	resp, err := ag.ProcessStream(t.Context(), "retry", "test", func(ev AgentEvent) error {
		if ev.Type == EventRetry {
			require.Equal(t, 2, ev.Retry.Attempt)
			require.True(t, ev.Retry.NextAt.After(time.Now()))
			scheduled = ev.Retry.NextAt
		}
		if ev.Type == EventRetryStarted {
			require.False(t, time.Now().Before(scheduled))
		}
		events = append(events, ev.Type)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "Recovered", resp.Content)
	require.Equal(t, []EventType{EventRetry, EventRetryStarted, EventDone}, events)
}
