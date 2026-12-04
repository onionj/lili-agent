package telegram_test

import (
	"testing"

	"github.com/onionj/lili-agent/internal/adapters/telegram"
	"github.com/onionj/lili-agent/pkg/logger"
)

func TestNewBotRejectsEmptyToken(t *testing.T) {
	_, err := telegram.NewBot("", "", nil, logger.NewDefault())
	if err == nil {
		t.Errorf("expected error for empty token")
	}
}
