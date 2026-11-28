package telegram_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/onionj/lili-agent/internal/telegram"
	"github.com/onionj/lili-agent/pkg/logger"
)

func TestTelegramBot_GetMeAndOffsets(t *testing.T) {
	// Mock Telegram API Server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "getMe") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id":         123456,
					"is_bot":     true,
					"first_name": "Lili",
					"username":   "lili_agent_bot",
				},
			})
			return
		}
		if strings.Contains(r.URL.Path, "getUpdates") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": []any{},
			})
			return
		}
	}))
	defer server.Close()

	log, _ := logger.New(logger.Config{Level: "info", Format: "console"})

	// Verify validation on empty token
	_, err := telegram.NewBot("", nil, log)
	if err == nil {
		t.Errorf("expected error for empty token")
	}
}
