package agent

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Updates are transient invalidations. SQLite remains the source of the transcript.
type SessionUpdate struct {
	Session  string `json:"session"`
	Reply    bool   `json:"reply,omitempty"`
	Activity bool   `json:"activity,omitempty"`
}

const updateCapacity = 128

type SessionUpdates struct {
	mu      sync.Mutex
	epoch   string
	seq     uint64
	recent  [updateCapacity]SessionUpdate
	changed chan struct{}
}

type UpdatePage struct {
	Cursor string          `json:"cursor"`
	Events []SessionUpdate `json:"events,omitempty"`
	Reset  bool            `json:"reset,omitempty"`
}

func newSessionUpdates() *SessionUpdates {
	return &SessionUpdates{epoch: uuid.NewString(), changed: make(chan struct{})}
}

func (u *SessionUpdates) Publish(session string, reply bool) {
	u.publish(SessionUpdate{Session: session, Reply: reply})
}

func (u *SessionUpdates) PublishActivity() {
	u.publish(SessionUpdate{Activity: true})
}

func (u *SessionUpdates) publish(event SessionUpdate) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.recent[u.seq%updateCapacity] = event
	u.seq++
	close(u.changed)
	u.changed = make(chan struct{})
}

func (u *SessionUpdates) snapshot(cursor string) (UpdatePage, <-chan struct{}) {
	u.mu.Lock()
	defer u.mu.Unlock()
	page := UpdatePage{Cursor: u.epoch + ":" + strconv.FormatUint(u.seq, 10)}
	if cursor == "" {
		return page, u.changed
	}
	epoch, n, _ := strings.Cut(cursor, ":")
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || epoch != u.epoch || seq > u.seq || u.seq-seq > updateCapacity {
		page.Reset = true
		return page, u.changed
	}
	for ; seq < u.seq; seq++ {
		page.Events = append(page.Events, u.recent[seq%updateCapacity])
	}
	return page, u.changed
}

func (u *SessionUpdates) Poll(ctx context.Context, cursor string, wait time.Duration) (UpdatePage, error) {
	page, changed := u.snapshot(cursor)
	if wait <= 0 || page.Reset || len(page.Events) > 0 {
		return page, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return UpdatePage{}, ctx.Err()
	case <-changed:
	case <-timer.C:
	}
	// Observe everything committed since registration, even on a timeout boundary.
	next, _ := u.snapshot(page.Cursor)
	return next, nil
}
