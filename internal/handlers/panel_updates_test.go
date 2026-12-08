package handlers_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestPanelPollSeesCommittedRepliesWithoutLeakingMessageText(t *testing.T) {
	ag, r, closeDB := setupTestAgent(t)
	defer closeDB()
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(r)
	call := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/panel/updates?"+q, nil))
		return w
	}
	for _, invalid := range []string{"-1", "bad", "31"} {
		require.Equal(t, 400, call("timeout="+invalid).Code)
	}
	var initial agent.UpdatePage
	require.NoError(t, json.Unmarshal(call("").Body.Bytes(), &initial))
	s := ag.GetSessionStore()
	require.NoError(t, s.AddMessage(t.Context(), "tg:42", llm.Message{Role: llm.RoleUser, Content: "private question"}))
	require.NoError(t, s.AddMessage(t.Context(), "tg:42", llm.Message{Role: llm.RoleAssistant, Content: "private answer"}))
	r1 := call("cursor=" + initial.Cursor + "&timeout=2")
	require.Equal(t, 200, r1.Code)
	require.NotContains(t, r1.Body.String(), "private")
	var page agent.UpdatePage
	require.NoError(t, json.Unmarshal(r1.Body.Bytes(), &page))
	require.Equal(t, []agent.SessionUpdate{{Session: "tg:42"}, {Session: "tg:42", Reply: true}}, page.Events)
}
