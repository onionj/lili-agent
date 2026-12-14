package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type shutdownChatModel struct {
	mockLLMClient
	started chan context.Context
	release chan struct{}
}

func (m *shutdownChatModel) ChatStream(ctx context.Context, req llm.ChatRequest, emit func(*llm.StreamChunk) error) (*llm.ChatResponse, error) {
	m.started <- ctx
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.release:
		return m.mockLLMClient.ChatStream(ctx, req, emit)
	}
}

func TestWebTurnSurvivesDisconnectUntilServerShutdown(t *testing.T) {
	model := &shutdownChatModel{started: make(chan context.Context, 1), release: make(chan struct{})}
	ag, router, cleanup := setupTestAgent(t, model)
	defer cleanup()
	lifetime, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	panel := handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault())
	panel.SetLifetime(lifetime)
	panel.RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1",
		strings.NewReader("session_id=shutdown-test&message=Start+test+turn"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	requestCtx, disconnect := context.WithCancel(request.Context())
	defer disconnect()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(httptest.NewRecorder(), request.WithContext(requestCtx))
	}()
	defer func() {
		close(model.release)
		<-done
	}()
	var modelCtx context.Context
	select {
	case modelCtx = <-model.started:
	case <-time.After(2 * time.Second):
		t.Fatal("model call did not start")
	}
	disconnect()
	require.NoError(t, modelCtx.Err(), "a closed tab must leave this turn running")

	shutdown()
	select {
	case <-done:
		require.ErrorIs(t, modelCtx.Err(), context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("the model call kept running during shutdown")
	}
}
