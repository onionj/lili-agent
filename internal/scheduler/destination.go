package scheduler

import (
	"context"
	"fmt"
)

const DefaultSessionID = "web-default"

type sessionKey struct{}
type destinationKey struct{}

type Destination struct {
	Channel string
	Chat    string
	Topic   string
}

// Routes dispatches external notifications after the assistant message is committed.
// Web clients receive that same committed message through session history.
type Routes map[string]func(context.Context, Destination, string) error

func (routes Routes) Send(ctx context.Context, d Destination, message string) error {
	if d.Channel == "web" {
		return nil
	}
	send := routes[d.Channel]
	if send == nil {
		return fmt.Errorf("no notification adapter for %q", d.Channel)
	}
	return send(ctx, d, message)
}

// WithSession records the originating conversation on tool calls.
func WithSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionKey{}, sessionID)
}

func WithDestination(ctx context.Context, d Destination) context.Context {
	return context.WithValue(ctx, destinationKey{}, d)
}

// SessionFromContext returns the actual source chat, including an empty value outside a chat.
func SessionFromContext(ctx context.Context) string {
	sessionID, _ := ctx.Value(sessionKey{}).(string)
	return sessionID
}

func DestinationFromContext(ctx context.Context) Destination {
	d, _ := ctx.Value(destinationKey{}).(Destination)
	if d.Channel == "" {
		return Destination{Channel: "web"}
	}
	return d
}
func deliverySession(sessionID string) string {
	if sessionID == "" || sessionID == "agent-scheduled" {
		return DefaultSessionID
	}
	return sessionID
}
