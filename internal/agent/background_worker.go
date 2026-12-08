package agent

import (
	"context"
	"sync"
	"time"

	"github.com/onionj/lili-agent/pkg/llm"
)

// ClearSession discards any pending review of the conversation being cleared.
func (a *Agent) ClearSession(ctx context.Context, sessionID string) error {
	a.forgetBackgroundReview(sessionID)
	return a.sessionStore.ClearSession(ctx, sessionID)
}

// DeleteSession discards pending reviews before removing their source conversation.
func (a *Agent) DeleteSession(ctx context.Context, sessionID string) error {
	a.forgetBackgroundReview(sessionID)
	return a.sessionStore.DeleteSession(ctx, sessionID)
}

func (a *Agent) forgetBackgroundReview(sessionID string) {
	if r := a.backgroundReview; r != nil {
		r.mu.Lock()
		if session := r.sessions[sessionID]; session != nil {
			if session.timer != nil {
				session.timer.Stop()
				session.timer = nil
			}
			if session.cancel != nil {
				session.cancel()
			}
			delete(r.sessions, sessionID)
		}
		r.mu.Unlock()
	}
}

const (
	maxReviewSessions = 512
	maxReviewWorkers  = 2
)

type backgroundReviewKey struct{}

type reviewMode uint8

const (
	memoryReview reviewMode = 1 << iota
	skillReview
)

// WithBackgroundReview marks an ordinary message from a trusted chat operator.
func WithBackgroundReview(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundReviewKey{}, true)
}

type reviewCandidate struct {
	pinnedFacts     []string
	turn            uint64
	user            string
	sourceMessageID string
	history         []llm.Message
	tools           []ToolExecutionRecord
	toolIterations  int
	memoryWritten   bool
	skillWritten    bool
	request         llm.ChatRequest
	client          llm.Client
	stream          bool
	final           llm.Message
}

type reviewSession struct {
	turn, delivered uint64
	memoryTurns     int
	skillIterations int
	timer           *time.Timer
	cancel          context.CancelFunc
}

type backgroundReviewer struct {
	mu          sync.Mutex
	workers     sync.WaitGroup
	sessions    map[string]*reviewSession
	sequence    uint64
	running     int
	memoryEvery int
	skillEvery  int
	idleDelay   time.Duration
	stopped     bool
	notify      func(context.Context, string) error
}

// EnableBackgroundReviewCadence configures independent memory and skill review intervals at startup.
func (a *Agent) EnableBackgroundReviewCadence(memoryEvery, skillEvery int, idleDelay time.Duration, notify func(context.Context, string) error) {
	if memoryEvery > 0 || skillEvery > 0 {
		a.backgroundReview = &backgroundReviewer{
			idleDelay: idleDelay, sessions: make(map[string]*reviewSession), memoryEvery: memoryEvery, skillEvery: skillEvery, notify: notify,
		}
	}
}

func (r *backgroundReviewer) recordDeliveredTurn(session *reviewSession, candidate *reviewCandidate) reviewMode {
	var due reviewMode
	if r.memoryEvery > 0 {
		if candidate.memoryWritten {
			session.memoryTurns = 0
		} else if session.memoryTurns < r.memoryEvery {
			session.memoryTurns++
		}
		if session.memoryTurns >= r.memoryEvery {
			due |= memoryReview
		}
	}
	if r.skillEvery > 0 {
		if candidate.skillWritten {
			session.skillIterations = 0
		} else {
			session.skillIterations += min(candidate.toolIterations, r.skillEvery-session.skillIterations)
		}
		if session.skillIterations >= r.skillEvery {
			due |= skillReview
		}
	}
	return due
}

func (s *reviewSession) completeReview(mode reviewMode) {
	if mode&memoryReview != 0 {
		s.memoryTurns = 0
	}
	if mode&skillReview != 0 {
		s.skillIterations = 0
	}
}

func (r *backgroundReviewer) beginTurn(sessionID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return 0
	}
	session := r.sessions[sessionID]
	if session == nil {
		if len(r.sessions) == maxReviewSessions {
			var oldestID string
			var oldest uint64 = r.sequence + 1
			for id, entry := range r.sessions {
				if entry.cancel == nil && entry.timer == nil && entry.turn < oldest {
					oldestID, oldest = id, entry.turn
				}
			}
			if oldestID == "" {
				return 0
			}
			delete(r.sessions, oldestID)
		}
		session = &reviewSession{}
		r.sessions[sessionID] = session
	}
	if session.timer != nil {
		session.timer.Stop()
		session.timer = nil
	}
	if session.cancel != nil {
		session.cancel()
	}
	r.sequence++
	session.turn = r.sequence
	return session.turn
}

// CompleteBackgroundReview is called after the normal chat reply is delivered.
func (a *Agent) CompleteBackgroundReview(ctx context.Context, resp *AgentResponse) {
	r := a.backgroundReview
	if r == nil || resp == nil || resp.review == nil || ctx.Err() != nil {
		return
	}
	candidate := resp.review
	r.mu.Lock()
	defer r.mu.Unlock()
	session := r.sessions[resp.SessionID]
	if r.stopped || session == nil || session.turn != candidate.turn || session.delivered == candidate.turn {
		return
	}
	session.delivered = candidate.turn
	mode := r.recordDeliveredTurn(session, candidate)
	fields := map[string]any{
		"session_id": resp.SessionID, "memory_turns": session.memoryTurns, "memory_every": r.memoryEvery,
		"skill_rounds": session.skillIterations, "skill_every": r.skillEvery,
		"foreground_memory_write": candidate.memoryWritten, "foreground_skill_write": candidate.skillWritten,
	}
	if mode == 0 {
		a.logger.Debug("background review cadence", fields)
		return
	}
	fields["memory_due"] = mode&memoryReview != 0
	fields["skill_due"] = mode&skillReview != 0
	var start func()
	start = func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.stopped || r.sessions[resp.SessionID] != session || session.turn != candidate.turn {
			return
		}
		if session.cancel != nil || r.running >= maxReviewWorkers {
			session.timer = time.AfterFunc(time.Second, start)
			return
		}
		session.timer = nil
		reviewCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		session.cancel = cancel
		r.running++
		a.logger.Info("background review started", fields)
		r.workers.Add(1)
		go func() {
			defer r.workers.Done()
			defer cancel()
			a.runBackgroundReview(reviewCtx, resp.SessionID, candidate, mode, r.notify)
			r.mu.Lock()
			defer r.mu.Unlock()
			session.cancel = nil
			r.running--
			if session.turn == candidate.turn && reviewCtx.Err() == nil {
				session.completeReview(mode)
			}
		}()
	}
	session.timer = time.AfterFunc(r.idleDelay, start)
}

// StopBackgroundReview cancels reviews before the session database closes.
func (a *Agent) StopBackgroundReview() {
	r := a.backgroundReview
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stopped = true
	for _, session := range r.sessions {
		if session.timer != nil {
			session.timer.Stop()
			session.timer = nil
		}
		if session.cancel != nil {
			session.cancel()
		}
	}
	r.mu.Unlock()
	r.workers.Wait()
}
