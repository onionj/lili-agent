package scheduler

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Timeouts separates inactivity from individual model requests and direct scripts.
type Timeouts struct {
	Idle         time.Duration
	ModelRequest time.Duration
	Script       time.Duration
}

func DefaultTimeouts() Timeouts {
	return Timeouts{Idle: 10 * time.Minute, ModelRequest: 2 * time.Minute, Script: time.Minute}
}

var ErrTaskIdle = errors.New("scheduled task stopped making progress")

type activityKey struct{}

// ReportProgress records observable progress for scheduled model tasks. Other
// turns can call it without installing a watchdog.
func ReportProgress(ctx context.Context) {
	if progress, ok := ctx.Value(activityKey{}).(func()); ok {
		progress()
	}
}

func watchActivity(parent context.Context, idle time.Duration) (context.Context, func()) {
	if idle == 0 {
		return parent, func() {}
	}

	ctx, cancel := context.WithCancelCause(parent)
	var mu sync.Mutex
	var timer *time.Timer
	last := time.Now()
	stopped := false
	mu.Lock()
	timer = time.AfterFunc(idle, func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped || ctx.Err() != nil {
			return
		}
		if remaining := idle - time.Since(last); remaining > 0 {
			timer.Reset(remaining)
			return
		}
		cancel(ErrTaskIdle)
	})
	mu.Unlock()

	progress := func() {
		mu.Lock()
		defer mu.Unlock()
		last = time.Now()
	}
	return context.WithValue(ctx, activityKey{}, progress), func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		timer.Stop()
		cancel(nil)
	}
}
