package transport_test

import (
	"context"
	"testing"

	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/stretchr/testify/require"
)

type testAdapter struct {
	target  channel.Destination
	message string
}

func (*testAdapter) ChannelID() string       { return "test-chat" }
func (*testAdapter) Start(transport.Ingress) {}
func (*testAdapter) Stop()                   {}
func (a *testAdapter) SendNotification(_ context.Context, d channel.Destination, message string) error {
	a.target, a.message = d, message
	return nil
}

func TestNewAdapterReceivesReminderAtOriginalTopic(t *testing.T) {
	a := &testAdapter{}
	var factory transport.Factory = func(transport.Runtime) (transport.Adapter, error) { return a, nil }
	adapter, err := factory(transport.Runtime{})
	require.NoError(t, err)
	registry := channel.NewRegistry()
	require.NoError(t, registry.Register(adapter))
	d := channel.Destination{Channel: a.ChannelID(), Chat: "team/room", Topic: "discussion"}
	ctx := (transport.Turn{Destination: d, Origin: "Test chat", Interrupt: true}).Context(t.Context())
	require.NoError(t, registry.Send(ctx, channel.DestinationFromContext(ctx), "review"))
	require.Equal(t, d, a.target)
	require.Equal(t, "review", a.message)
	require.Error(t, registry.Register(adapter))
}
