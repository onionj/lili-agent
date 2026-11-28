package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInterruptingTurnReservationsPreserveCheckpointOrder(t *testing.T) {
	a := &Agent{}
	ctx := WithInterruptingTurn(context.Background())
	first, finishFirst, interrupted, err := a.acquireSessionTurn(ctx, "conversation")
	require.NoError(t, err)
	require.False(t, interrupted)

	type reservation struct {
		ctx         context.Context
		finish      func()
		interrupted bool
		err         error
	}
	reserve := func() <-chan reservation {
		arrived := make(chan reservation, 1)
		go func() {
			run, finish, interrupted, err := a.acquireSessionTurn(ctx, "conversation")
			arrived <- reservation{run, finish, interrupted, err}
		}()
		return arrived
	}
	second := reserve()
	select {
	case <-first.Done():
		require.ErrorIs(t, context.Cause(first), ErrSteered)
	case <-time.After(time.Second):
		t.Fatal("follow-up did not immediately cancel the active turn")
	}
	waiting, _ := a.sessionCancels.Load("conversation")
	third := reserve()
	require.Eventually(t, func() bool {
		current, _ := a.sessionCancels.Load("conversation")
		// The latest reservation changed after admission of both follow-ups.
		return current != nil && current != waiting && len(second) == 0 && len(third) == 0
	}, time.Second, time.Millisecond)
	finishFirst()
	middle := <-second
	require.NoError(t, middle.err)
	require.True(t, middle.interrupted)
	select {
	case <-middle.ctx.Done():
		require.ErrorIs(t, context.Cause(middle.ctx), ErrSteered)
	case <-time.After(time.Second):
		t.Fatal("latest input did not supersede the waiting turn")
	}
	middle.finish()
	last := <-third
	require.NoError(t, last.err)
	defer last.finish()
	require.True(t, last.interrupted)
	require.NoError(t, last.ctx.Err())
}
