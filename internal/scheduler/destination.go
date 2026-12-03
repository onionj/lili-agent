package scheduler

import "context"

const DefaultSessionID = "web-default"

type sessionKey struct{}

// WithSession records the originating conversation on tool calls.
func WithSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionKey{}, sessionID)
}

// SessionFromContext returns the actual source chat, including an empty value outside a chat.
func SessionFromContext(ctx context.Context) string {
	sessionID, _ := ctx.Value(sessionKey{}).(string)
	return sessionID
}

func deliverySession(sessionID string) string {
	if sessionID == "" || sessionID == "agent-scheduled" {
		return DefaultSessionID
	}
	return sessionID
}
