package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSessionUpdatesBroadcastReplayTimeoutAndReset(t *testing.T) {
	u := newSessionUpdates()
	base, err := u.Poll(t.Context(), "", 0)
	require.NoError(t, err)
	done := make(chan UpdatePage, 2)
	for range 2 {
		go func() { p, _ := u.Poll(t.Context(), base.Cursor, time.Second); done <- p }()
	}
	u.Publish("tg:demo", true)
	for range 2 {
		p := <-done
		require.Equal(t, []SessionUpdate{{Session: "tg:demo", Reply: true}}, p.Events)
	}
	fresh, err := u.Poll(t.Context(), base.Cursor, 0)
	require.NoError(t, err)
	start := time.Now()
	empty, err := u.Poll(t.Context(), fresh.Cursor, 15*time.Millisecond)
	require.NoError(t, err)
	require.Empty(t, empty.Events)
	require.GreaterOrEqual(t, time.Since(start), 15*time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = u.Poll(ctx, fresh.Cursor, time.Minute)
	require.ErrorIs(t, err, context.Canceled)
	u.PublishActivity()
	pulse, err := u.Poll(t.Context(), fresh.Cursor, 0)
	require.NoError(t, err)
	require.Equal(t, []SessionUpdate{{Activity: true}}, pulse.Events)
	for range updateCapacity {
		u.Publish("next", false)
	}
	stale, err := u.Poll(t.Context(), base.Cursor, time.Second)
	require.NoError(t, err)
	require.True(t, stale.Reset)
	require.Empty(t, stale.Events)
	restart, _ := newSessionUpdates().Poll(t.Context(), fresh.Cursor, time.Second)
	require.True(t, restart.Reset)
}
