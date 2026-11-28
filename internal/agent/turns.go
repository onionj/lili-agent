package agent

import (
	"context"
	"errors"
)

// ErrStoppedByUser marks explicit user cancellation of a turn.
var ErrStoppedByUser = errors.New("the user stopped the active turn")

type scheduledTurnKey string

type midTurnFollowupKey struct{}
type replaceTurnKey struct{}

// WithMidTurnFollowup tells the next model request that this input interrupted active work.
func WithMidTurnFollowup(ctx context.Context) context.Context {
	return context.WithValue(ctx, midTurnFollowupKey{}, true)
}

// WithInterruptingTurn admits a submitted message as the newest turn.
func WithInterruptingTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, replaceTurnKey{}, true)
}

type sessionTurn struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// acquireSessionTurn serializes turns without tying background web work to its HTTP client.
func (a *Agent) acquireSessionTurn(ctx context.Context, turnKey any) (context.Context, func(), bool, error) {
	replace, _ := ctx.Value(replaceTurnKey{}).(bool)
	run, cancel := context.WithCancelCause(ctx)
	turn := &sessionTurn{cancel: cancel, done: make(chan struct{})}
	release := func() {
		cancel(nil)
		a.sessionCancels.CompareAndDelete(turnKey, turn)
		close(turn.done)
	}

	if replace {
		// Reserve the new turn before signaling cancellation. Additional messages
		// can then supersede it while it waits for the earlier checkpoint.
		previous, occupied := a.sessionCancels.Swap(turnKey, turn)
		if occupied {
			old := previous.(*sessionTurn)
			old.cancel(ErrSteered)
			<-old.done
		}
		return run, release, occupied, nil
	}

	for {
		// Telegram may steer a run immediately after admitting its message.
		// Let the canceled turn persist its input and checkpoint before the follow-up.
		cause := context.Cause(ctx)
		userCanceled := errors.Is(cause, ErrSteered) || errors.Is(cause, ErrStoppedByUser)
		if err := ctx.Err(); err != nil && !userCanceled {
			cancel(nil)
			return nil, nil, false, err
		}
		active, occupied := a.sessionCancels.LoadOrStore(turnKey, turn)
		if !occupied {
			return run, release, false, nil
		}
		select {
		case <-ctx.Done():
			cancel(nil)
			return nil, nil, false, ctx.Err()
		case <-active.(*sessionTurn).done:
		}
	}
}

func (a *Agent) stopSessionTurn(sessionID string, cause error) bool {
	if active, ok := a.sessionCancels.Load(sessionID); ok {
		active.(*sessionTurn).cancel(cause)
		return true
	}
	return false
}

// SteerSession stops the current iteration so the next prompt can continue the conversation.
func (a *Agent) SteerSession(sessionID string) bool {
	return a.stopSessionTurn(sessionID, ErrSteered)
}
