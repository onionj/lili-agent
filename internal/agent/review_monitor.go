package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

type ReviewChange struct{ Target, Before, After string }
type ReviewRequestUsage struct {
	Input, Output int
	Cached        *int
}
type ReviewTrace struct {
	UnmatchedEvidence int                  `json:",omitempty"`
	Requests          []ReviewRequestUsage `json:",omitempty"`
	ReusedPrefix      bool                 `json:",omitempty"`
	UserExcerpt       string
	Tools             []string
	Failure           string `json:",omitempty"`
	Proposal          string
}

type ReviewRun struct {
	Trace         *ReviewTrace
	Started       time.Time
	Outcome       string
	Memory, Skill bool
	Calls, Tokens int
	Changes       []ReviewChange
}
type ReviewMonitor struct {
	MemoryEvery, SkillEvery, MemoryRemaining, SkillRemaining int
	Page, Pages, Total                                       int
	Running                                                  bool
	Runs                                                     []ReviewRun
}

func (a *Agent) ReviewMonitor(ctx context.Context, sessionID string) (ReviewMonitor, error) {
	return a.ReviewMonitorPage(ctx, sessionID, 1)
}

func (a *Agent) ReviewMonitorPage(ctx context.Context, sessionID string, page int) (ReviewMonitor, error) {
	const pageSize = 5
	var m ReviewMonitor
	if r := a.backgroundReview; r != nil {
		r.mu.Lock()
		m.MemoryEvery, m.SkillEvery = r.memoryEvery, r.skillEvery
		m.MemoryRemaining, m.SkillRemaining = r.memoryEvery, r.skillEvery
		if s := r.sessions[sessionID]; s != nil {
			m.MemoryRemaining -= s.memoryTurns
			m.SkillRemaining -= s.skillIterations
			m.Running = s.cancel != nil
		}
		r.mu.Unlock()
	}
	tx, err := a.sessionStore.db.BeginTx(ctx, nil)
	if err != nil {
		return m, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_review_runs WHERE session_id=?", sessionID).Scan(&m.Total); err != nil {
		return m, err
	}
	m.Pages = max(1, (m.Total+pageSize-1)/pageSize)
	m.Page = max(1, min(page, m.Pages))
	rows, err := tx.QueryContext(ctx, `SELECT r.created_at,r.scope,r.outcome,r.calls,r.tokens,r.changes,COALESCE(t.trace,'')
	FROM agent_review_runs r LEFT JOIN agent_review_traces t ON t.run_id=r.id
	WHERE r.session_id=? ORDER BY r.id DESC LIMIT ? OFFSET ?`, sessionID, pageSize, (m.Page-1)*pageSize)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var run ReviewRun
		var scope reviewMode
		var changes, trace string
		if err := rows.Scan(&run.Started, &scope, &run.Outcome, &run.Calls, &run.Tokens, &changes, &trace); err != nil {
			return m, err
		}
		if err := json.Unmarshal([]byte(changes), &run.Changes); err != nil {
			return m, err
		}
		if trace != "" {
			if err := json.Unmarshal([]byte(trace), &run.Trace); err != nil {
				return m, err
			}
		}
		run.Memory, run.Skill = scope&memoryReview != 0, scope&skillReview != 0
		m.Runs = append(m.Runs, run)
	}
	return m, rows.Err()
}

func memoryReviewText(text string, pinned bool) string {
	if pinned {
		return "📌 " + text
	}
	return text
}

func (s *SessionStore) finishReview(ctx context.Context, id int64, sessionID string, start time.Time, outcome string, run ReviewRun, changes string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE agent_review_runs SET outcome=?,calls=?,tokens=?,changes=? WHERE id=? AND session_id=? AND created_at=?", outcome, run.Calls, run.Tokens, changes, id, sessionID, start)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	trace, err := json.Marshal(run.Trace)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO agent_review_traces(run_id,trace) VALUES(?,?)", id, string(trace)); err != nil {
		return err
	}
	return tx.Commit()
}

// reviewResultPrefix reports completed work to its own conversation on the next
// user turn. That turn persists its prefix, keeping subsequent replays stable.
func (s *SessionStore) reviewResultPrefix(ctx context.Context, sessionID string) (string, error) {
	var scope int
	var outcome string
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT scope,outcome,COALESCE(json_array_length(changes),0) FROM agent_review_runs
 WHERE session_id=? AND outcome NOT IN ('unfinished','interrupted')
 AND created_at >= (SELECT MAX(created_at) FROM agent_chat_messages WHERE session_id=? AND role='user')
 ORDER BY id DESC LIMIT 1`, sessionID, sessionID).Scan(&scope, &outcome, &count)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	kind := "memory and skills"
	switch reviewMode(scope) {
	case memoryReview:
		kind = "memory"
	case skillReview:
		kind = "skills"
	}
	return fmt.Sprintf("[Background %s review: %s, %d changes.]\n", kind, outcome, count), nil
}
