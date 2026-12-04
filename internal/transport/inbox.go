package transport

import (
	"context"
	"strings"
	"sync"

	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
)

// Delivery carries verified input and presentation data for one conversation.
type Delivery[T any] struct {
	Turn    Turn
	Text    string
	Files   []ReceiveFile
	Command Command
	Args    string
	View    T
}

type Inbox[T any] struct {
	mu       sync.Mutex
	sessions map[string]*conversation[T]
}

type conversation[T any] struct {
	active  context.CancelCauseFunc
	pending []queuedDelivery[T]
}

type queuedDelivery[T any] struct {
	Delivery[T]
	parent      context.Context
	run         func(context.Context, string, Delivery[T])
	interrupted bool
}

// Submit interrupts the active model turn and coalesces follow-ups that arrive
// while it is unwinding. Queued local commands keep their order.
func (i *Inbox[T]) Submit(ctx context.Context, id string, work Delivery[T], run func(context.Context, string, Delivery[T])) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.sessions == nil {
		i.sessions = make(map[string]*conversation[T])
	}
	state := i.sessions[id]
	if state == nil {
		state = &conversation[T]{}
		i.sessions[id] = state
		go i.drain(id, state)
	}
	item := queuedDelivery[T]{Delivery: work, parent: context.WithoutCancel(ctx), run: run}
	if work.Command.Name == "" {
		if state.active != nil {
			state.active(agent.ErrSteered)
			item.interrupted = true
		}
		if n := len(state.pending); n > 0 {
			last := &state.pending[n-1]
			if last.Command.Name == "" && last.Turn == work.Turn && len(last.Files)+len(work.Files) <= attachments.MaxFiles {
				item.Text = strings.TrimSpace(last.Text + "\n\n" + work.Text)
				item.Files = append(last.Files, work.Files...)
				item.interrupted = last.interrupted || item.interrupted
				*last = item
				return
			}
		}
	}
	state.pending = append(state.pending, item)
}

func (i *Inbox[T]) Busy(id string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	state := i.sessions[id]
	return state != nil && (state.active != nil || len(state.pending) > 0)
}

func (i *Inbox[T]) Stop(id string, cancelModel func(string) bool) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	var stopped bool
	if state := i.sessions[id]; state != nil {
		if state.active != nil {
			state.active(agent.ErrStoppedByUser)
			stopped = true
		}
		pending := state.pending[:0]
		for _, work := range state.pending {
			if work.Command.Name == "" {
				stopped = true
			} else {
				pending = append(pending, work)
			}
		}
		clear(state.pending[len(pending):])
		state.pending = pending
	}
	return cancelModel(id) || stopped
}

func (i *Inbox[T]) drain(id string, state *conversation[T]) {
	for {
		i.mu.Lock()
		if len(state.pending) == 0 {
			delete(i.sessions, id)
			i.mu.Unlock()
			return
		}
		work := state.pending[0]
		state.pending[0] = queuedDelivery[T]{}
		state.pending = state.pending[1:]
		ctx, cancel := context.WithCancelCause(work.parent)
		if work.Command.Name == "" {
			state.active = cancel
			work.Turn.Interrupt = true
		}
		i.mu.Unlock()

		ctx = work.Turn.Context(ctx)
		if work.interrupted {
			ctx = agent.WithMidTurnFollowup(ctx)
		}
		work.run(ctx, id, work.Delivery)
		cancel(nil)

		i.mu.Lock()
		state.active = nil
		i.mu.Unlock()
	}
}
