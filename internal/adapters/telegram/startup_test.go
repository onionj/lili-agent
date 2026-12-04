package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

type startupTransport func(*http.Request) (*http.Response, error)

func (transport startupTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestBotConstructionDoesNotContactTelegram(t *testing.T) {
	previous := http.DefaultTransport
	http.DefaultTransport = startupTransport(func(*http.Request) (*http.Response, error) {
		t.Error("NewBot contacted Telegram")
		return nil, fmt.Errorf("unexpected request")
	})
	defer func() { http.DefaultTransport = previous }()

	bot, err := NewBot("101:fixture", "", nil, logger.NewDefault())
	require.NoError(t, err)
	bot.Stop()
}

func TestTelegramPollingDoesNotWaitForCommandRegistration(t *testing.T) {
	bot, err := NewBot("101:fixture", "", nil, logger.NewDefault())
	require.NoError(t, err)
	defer bot.Stop()

	commands := make(chan struct{}, 1)
	poll := make(chan struct{}, 1)
	bot.httpClient = &http.Client{Transport: startupTransport(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/getMe"):
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"username":"fixture_bot"}}`))}, nil
		case strings.HasSuffix(req.URL.Path, "/setMyCommands"):
			commands <- struct{}{}
		case strings.HasSuffix(req.URL.Path, "/getUpdates"):
			poll <- struct{}{}
		default:
			return nil, fmt.Errorf("unexpected Telegram method")
		}
		<-req.Context().Done()
		return nil, context.Canceled
	})}

	bot.Start(nil)
	for _, started := range []<-chan struct{}{commands, poll} {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("Telegram initialization did not start both requests independently")
		}
	}
	require.Equal(t, "fixture_bot", bot.username)
}
