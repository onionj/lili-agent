// Package channel routes notifications back to the transport that received the turn.
package channel

import (
	"context"
	"fmt"
)

type Sender interface {
	Send(context.Context, Destination, string) error
}
type Adapter interface {
	ChannelID() string
	SendNotification(context.Context, Destination, string) error
}

// Register adapters at startup, before starting notification workers.
type Registry struct{ adapters map[string]Adapter }

func NewRegistry() *Registry { return &Registry{adapters: map[string]Adapter{WebID: webInbox{}}} }

func (r *Registry) Register(a Adapter) error {
	id := a.ChannelID()
	if id == "" {
		return fmt.Errorf("channel ID is empty")
	}
	if _, ok := r.adapters[id]; ok {
		return fmt.Errorf("channel %q is already registered", id)
	}
	r.adapters[id] = a
	return nil
}

func (r *Registry) Send(ctx context.Context, d Destination, msg string) error {
	a, ok := r.adapters[d.Channel]
	if !ok {
		return fmt.Errorf("unknown notification channel %q", d.Channel)
	}
	return a.SendNotification(ctx, d, msg)
}

const WebID = "web"

type webInbox struct{}

func (webInbox) ChannelID() string { return WebID }

// Web clients read the message already committed to session history.
func (webInbox) SendNotification(context.Context, Destination, string) error { return nil }
