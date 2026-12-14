package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const maxManualOutputBytes = 256 << 10
const manualOutputPageChars = 6000

type ManualRunResult struct {
	ID         string     `json:"run_id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Output     string     `json:"output,omitempty"`
	Truncated  bool       `json:"truncated,omitempty"`
	NextOffset *int       `json:"next_offset,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// RunNow starts one extra execution of a cron with its existing destination and toolsets.
func (r *Runner) RunNow(requestCtx context.Context, requester string, job Job) (string, error) {
	if strings.TrimSpace(requester) == "" {
		return "", errors.New("manual runs require a requesting conversation")
	}
	if !job.IsRecurring || (job.Status != "active" && job.Status != "paused") {
		return "", errors.New("run_now requires an active or paused recurring schedule")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.isRunning {
		return "", errors.New("scheduler is stopped")
	}
	if r.runningJobs[job.ID] {
		return "", errors.New("schedule is already running")
	}
	ctx := r.runContext
	id := uuid.NewString()
	if _, err := r.manager.db.ExecContext(requestCtx, `
		INSERT INTO agent_schedule_runs(id, job_name, request_session, status, started_at)
		VALUES (?, ?, ?, 'running', ?)`, id, job.Name, requester, time.Now().UTC()); err != nil {
		return "", err
	}
	r.runningJobs[job.ID] = true
	r.manualRuns[id] = true
	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.manualRuns, id)
			delete(r.runningJobs, job.ID)
			r.mu.Unlock()
		}()
		if ctx.Err() == nil {
			r.executeJob(ctx, job, id)
		}
	}()
	return id, nil
}

func (r *Runner) ManualRunResult(ctx context.Context, requester, id string, offset int) (ManualRunResult, error) {
	if uuid.Validate(id) != nil || offset < 0 {
		return ManualRunResult{}, errors.New("provide a valid run_id and non-negative offset")
	}
	r.mu.Lock()
	running := r.manualRuns[id]
	r.mu.Unlock()
	var result ManualRunResult
	if err := r.manager.db.QueryRowContext(ctx, `
		SELECT id, job_name, status, output, truncated, started_at, finished_at
		FROM agent_schedule_runs WHERE id = ? AND request_session = ?`, id, requester).
		Scan(&result.ID, &result.Name, &result.Status, &result.Output, &result.Truncated, &result.StartedAt, &result.FinishedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ManualRunResult{}, errors.New("manual run not found for this conversation")
		}
		return ManualRunResult{}, err
	}
	if result.Status == "running" && !running {
		result.Status = "interrupted"
	}
	output := []rune(result.Output)
	start := min(offset, len(output))
	end := start + min(manualOutputPageChars, len(output)-start)
	result.Output = string(output[start:end])
	if end < len(output) {
		result.NextOffset = &end
	}
	return result, nil
}

func (r *Runner) completeManualRun(ctx context.Context, id, output string, failed bool) error {
	status := "completed"
	if failed {
		status = "failed"
	}
	output = strings.ToValidUTF8(output, "\uFFFD")
	truncated := len(output) > maxManualOutputBytes
	if truncated {
		end := maxManualOutputBytes
		for !utf8.RuneStart(output[end]) {
			end--
		}
		output = output[:end]
	}
	_, err := r.manager.db.ExecContext(ctx, `
		UPDATE agent_schedule_runs SET status = ?, output = ?, truncated = ?, finished_at = ?
		WHERE id = ? AND status = 'running'`, status, output, truncated, time.Now().UTC(), id)
	return err
}
