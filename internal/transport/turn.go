package transport

import (
	"context"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/channel"
)

// Turn carries the verified routing information supplied by an inbound adapter.
// Authorization remains with the adapter that authenticated the sender.
type Turn struct {
	Destination channel.Destination
	Origin      string
	Language    string
	Interrupt   bool
}

func (t Turn) Context(parent context.Context) context.Context {
	ctx := channel.WithDestination(parent, t.Destination)
	if t.Origin != "" {
		ctx = agent.WithSessionOrigin(ctx, t.Origin)
	}
	if t.Language != "" {
		ctx = agent.WithSessionLanguage(ctx, t.Language)
	}
	if t.Interrupt {
		ctx = agent.WithInterruptingTurn(ctx)
	}
	return ctx
}
