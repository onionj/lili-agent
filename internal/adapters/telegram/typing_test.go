package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestTelegramTypingTopicFromIncomingMessage(t *testing.T) {
	for _, tt := range []struct {
		name, update          string
		wantReply, wantTyping int
	}{
		{"private", `{"chat":{"id":42,"type":"private"}}`, 0, 0},
		{"forum general", `{"chat":{"id":-123,"type":"supergroup","is_forum":true}}`, 0, 1},
		{"forum general explicit", `{"chat":{"id":-123,"type":"supergroup","is_forum":true},"is_topic_message":true,"message_thread_id":1}`, 0, 1},
		{"forum topic", `{"chat":{"id":-123,"type":"supergroup","is_forum":true},"is_topic_message":true,"message_thread_id":77}`, 77, 77},
		{"ordinary group reply", `{"chat":{"id":-123,"type":"supergroup"},"message_thread_id":77}`, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var msg Message
			require.NoError(t, json.Unmarshal([]byte(tt.update), &msg))
			require.Equal(t, tt.wantReply, msg.topicID())
			require.Equal(t, tt.wantTyping, msg.typingTopicID())
		})
	}
}

func TestTelegramTypingCadenceIncludesRequestLatency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requests := make(chan sendActionPayload, 3)
		bot := &Bot{
			apiBaseURL: "http://telegram.example",
			logger:     logger.NewDefault(),
			httpClient: &http.Client{Transport: startupTransport(func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				var payload sendActionPayload
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				requests <- payload
				time.Sleep(1500 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":true}`)),
				}, nil
			})},
		}

		_, stop := bot.startTyping(context.Background(), -123, 77)
		defer stop()
		synctest.Wait()
		require.Len(t, requests, 1)
		want := sendActionPayload{ChatID: -123, MessageThreadID: 77, Action: "typing"}
		require.Equal(t, want, <-requests)

		time.Sleep(3 * time.Second)
		synctest.Wait()
		require.Len(t, requests, 1, "renewal should start at three seconds even if the first request was slow")
		require.Equal(t, want, <-requests)

		stop()
		time.Sleep(6 * time.Second)
		require.Empty(t, requests)
	})
}
