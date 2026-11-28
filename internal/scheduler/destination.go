package scheduler

import "context"

const DefaultSessionID = "web-default"

type sessionKey struct{}
type telegramDestinationKey struct{}

type telegramDestination struct {
	chatID   int64
	threadID int
}

// WithSession records the originating conversation on tool calls.
func WithSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionKey{}, sessionID)
}

// WithTelegramDestination records the chat and topic from a Telegram update.
func WithTelegramDestination(ctx context.Context, chatID int64, threadID int) context.Context {
	return context.WithValue(ctx, telegramDestinationKey{}, telegramDestination{chatID: chatID, threadID: threadID})
}

// SessionFromContext returns the actual source chat, including an empty value outside a chat.
func SessionFromContext(ctx context.Context) string {
	sessionID, _ := ctx.Value(sessionKey{}).(string)
	return sessionID
}

func DestinationFromContext(ctx context.Context) (sessionID string, chatID int64, threadID int) {
	sessionID, _ = ctx.Value(sessionKey{}).(string)
	destination, _ := ctx.Value(telegramDestinationKey{}).(telegramDestination)
	return deliverySession(sessionID), destination.chatID, destination.threadID
}

func deliverySession(sessionID string) string {
	if sessionID == "" || sessionID == "agent-scheduled" {
		return DefaultSessionID
	}
	return sessionID
}
