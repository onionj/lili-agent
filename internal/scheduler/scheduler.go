package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/robfig/cron/v3"
)

type Mode string

const (
	ModeReminder Mode = "reminder"
	ModeTask     Mode = "task"
)

// Job represents a scheduled reminder or recurring cron job
type Job struct {
	ID          string      `json:"id"`
	SessionID   string      `json:"session_id"`
	ChatID      int64       `json:"chat_id"`
	ThreadID    int         `json:"thread_id"`
	TaskPrompt  string      `json:"task_prompt"`
	ContextMode ContextMode `json:"context_mode"`
	Mode        Mode        `json:"mode"`
	CronExpr    string      `json:"cron_expr,omitempty"`
	RunAt       *time.Time  `json:"run_at,omitempty"`
	IsRecurring bool        `json:"is_recurring"`
	Status      string      `json:"status"` // active, paused, completed
	LastRunAt   *time.Time  `json:"last_run_at,omitempty"`
	NextRunAt   *time.Time  `json:"next_run_at,omitempty"`
	LastResult  string      `json:"last_result,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

type Manager struct {
	db     *sql.DB
	parser cron.Parser
}

func NewManager(db *sql.DB) *Manager {
	return &Manager{
		db:     db,
		parser: cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor),
	}
}

// CreateReminder schedules a one-off reminder.
func (m *Manager) CreateReminder(ctx context.Context, sessionID string, chatID int64, threadID int, text string, runAt time.Time) (*Job, error) {
	return m.Create(ctx, Job{SessionID: sessionID, ChatID: chatID, ThreadID: threadID, TaskPrompt: text, Mode: ModeReminder, RunAt: &runAt})
}

// Create saves a new one-off or recurring job.
func (m *Manager) Create(ctx context.Context, job Job) (*Job, error) {
	now := time.Now().UTC()
	job.ID = uuid.New().String()
	job.SessionID = deliverySession(job.SessionID)
	job.Status = "active"
	job.CreatedAt, job.UpdatedAt = now, now
	job.IsRecurring = job.CronExpr != ""

	if job.Mode != ModeReminder && job.Mode != ModeTask {
		return nil, fmt.Errorf("invalid schedule mode %q", job.Mode)
	}
	if job.ContextMode == "" {
		job.ContextMode = ContextIsolated
	}
	if err := validateContextMode(job.ContextMode, job); err != nil {
		return nil, err
	}
	if job.RunAt != nil {
		runAt := job.RunAt.UTC()
		job.RunAt = &runAt
	}
	job.NextRunAt = job.RunAt
	if job.IsRecurring {
		schedule, err := m.parser.Parse(job.CronExpr)
		if err != nil {
			return nil, fmt.Errorf("invalid cron expression %q: %w", job.CronExpr, err)
		}
		nextRun := schedule.Next(now)
		job.RunAt = nil
		job.NextRunAt = &nextRun
	}
	if job.NextRunAt == nil || job.NextRunAt.IsZero() {
		return nil, fmt.Errorf("schedule has no next run time")
	}

	query := `
	INSERT INTO agent_schedules (
		id, session_id, chat_id, thread_id, task_prompt, mode, context_mode, cron_expr, run_at,
		is_recurring, status, next_run_at, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err := m.db.ExecContext(ctx, query, job.ID, job.SessionID, job.ChatID, job.ThreadID, job.TaskPrompt,
		job.Mode, job.ContextMode, job.CronExpr, job.RunAt, job.IsRecurring, job.Status, job.NextRunAt, now, now)
	if err != nil {
		return nil, fmt.Errorf("failed to create schedule: %w", err)
	}
	return &job, nil
}

// ListAll returns all scheduled jobs.
func (m *Manager) ListAll(ctx context.Context) ([]Job, error) {
	return m.listJobs(ctx, "ORDER BY created_at DESC")
}

// ListInSession returns scheduled jobs belonging to the originating conversation.
func (m *Manager) ListInSession(ctx context.Context, sessionID string) ([]Job, error) {
	return m.listJobs(ctx, "WHERE session_id = ? ORDER BY created_at DESC", sessionID)
}

func (m *Manager) listJobs(ctx context.Context, clause string, args ...any) ([]Job, error) {
	query := `
	SELECT id, session_id, chat_id, thread_id, task_prompt, mode, context_mode, COALESCE(cron_expr, ''), run_at,
	       is_recurring, status, last_run_at, next_run_at, COALESCE(last_result, ''), created_at, updated_at
	FROM agent_schedules ` + clause

	rows, err := m.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		var j Job
		err := rows.Scan(
			&j.ID, &j.SessionID, &j.ChatID, &j.ThreadID, &j.TaskPrompt, &j.Mode, &j.ContextMode, &j.CronExpr,
			&j.RunAt, &j.IsRecurring, &j.Status, &j.LastRunAt, &j.NextRunAt, &j.LastResult,
			&j.CreatedAt, &j.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// Delete removes a scheduled job
func (m *Manager) Delete(ctx context.Context, id string) error {
	query := `DELETE FROM agent_schedules WHERE id = ?`
	_, err := m.db.ExecContext(ctx, query, id)
	return err
}

// DeleteInSession removes a schedule belonging to the originating conversation.
func (m *Manager) DeleteInSession(ctx context.Context, sessionID, id string) error {
	result, err := m.db.ExecContext(ctx, `DELETE FROM agent_schedules WHERE id = ? AND session_id = ?`, id, sessionID)
	if err != nil {
		return err
	}
	matched, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if matched == 0 {
		return fmt.Errorf("no schedule with ID %q in this conversation", id)
	}
	return nil
}

// TogglePause flips job status between active and paused
func (m *Manager) TogglePause(ctx context.Context, id string) error {
	query := `
	UPDATE agent_schedules
	SET status = CASE WHEN status = 'active' THEN 'paused' ELSE 'active' END,
	    updated_at = ?
	WHERE id = ? AND status IN ('active', 'paused')`
	_, err := m.db.ExecContext(ctx, query, time.Now().UTC(), id)
	return err
}

// PauseInSession pauses a schedule belonging to the originating conversation.
func (m *Manager) PauseInSession(ctx context.Context, sessionID, id string) error {
	result, err := m.db.ExecContext(ctx, `
		UPDATE agent_schedules SET status = 'paused', updated_at = ?
		WHERE id = ? AND session_id = ? AND status IN ('active', 'paused')`,
		time.Now().UTC(), id, sessionID)
	if err != nil {
		return err
	}
	matched, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if matched == 0 {
		return fmt.Errorf("no pausable schedule with ID %q in this conversation", id)
	}
	return nil
}

// GetDueJobs returns active jobs whose next_run_at is now or in the past.
func (m *Manager) GetDueJobs(ctx context.Context) ([]Job, error) {
	return m.listJobs(ctx, "WHERE status = 'active' AND next_run_at <= ? ORDER BY next_run_at", time.Now().UTC())
}

type persistDeliveryFunc func(context.Context, *sql.Tx, string, string) error

func (m *Manager) recordDelivery(ctx context.Context, job Job, message, runResult string, persist persistDeliveryFunc) (bool, error) {
	now := time.Now().UTC()
	status := "completed"
	var nextRun *time.Time

	if job.IsRecurring {
		schedule, err := m.parser.Parse(job.CronExpr)
		if err != nil {
			return false, err
		}
		next := schedule.Next(now)
		nextRun = &next
		status = "active"
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	query := `
	UPDATE agent_schedules
	SET status = ?, last_run_at = ?, next_run_at = ?, last_result = ?, updated_at = ?
	WHERE id = ? AND status = 'active' AND next_run_at = ?`
	result, err := tx.ExecContext(ctx, query, status, now, nextRun, runResult, now, job.ID, job.NextRunAt)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return false, err
	}
	if err := persist(ctx, tx, deliverySession(job.SessionID), message); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// Runner executes scheduled jobs in background
type Runner struct {
	manager      *Manager
	logger       *logger.Logger
	processFn    func(ctx context.Context, sessionID, taskPrompt string) (string, error)
	codeRunnerFn func(ctx context.Context, lang, code string) (string, error)
	language     func() string
	timeouts     func() Timeouts
	persistFn    persistDeliveryFunc
	notifyFn     func(chatID int64, threadID int, message string) error
	cancelRun    context.CancelFunc
	mu           sync.Mutex
	isRunning    bool
}

func (r *Runner) SetCodeRunner(fn func(ctx context.Context, lang, code string) (string, error)) {
	r.codeRunnerFn = fn
}

func (r *Runner) SetLanguage(language func() string) {
	r.language = language
}

// SetTimeouts supplies the settings snapshot for each new run.
func (r *Runner) SetTimeouts(timeouts func() Timeouts) {
	r.timeouts = timeouts
}

func NewRunner(
	mgr *Manager,
	log *logger.Logger,
	processFn func(ctx context.Context, sessionID, taskPrompt string) (string, error),
	persistFn persistDeliveryFunc,
	notifyFn func(chatID int64, threadID int, message string) error,
) *Runner {
	return &Runner{
		manager:   mgr,
		logger:    log,
		processFn: processFn,
		persistFn: persistFn,
		notifyFn:  notifyFn,
	}
}

func (r *Runner) Start() {
	r.mu.Lock()
	if r.isRunning {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(context.Background())
	r.cancelRun = cancel
	r.isRunning = true
	r.mu.Unlock()

	r.logger.Info("Starting Scheduler Runner background worker", nil)
	ticker := time.NewTicker(10 * time.Second)

	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				r.logger.Info("Scheduler Runner stopped", nil)
				return
			case <-ticker.C:
				r.checkDueJobs(runCtx)
			}
		}
	}()
}

func (r *Runner) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.isRunning {
		return
	}
	r.isRunning = false
	r.cancelRun()
}

func (r *Runner) checkDueJobs(runCtx context.Context) {
	ctx, cancel := context.WithTimeout(runCtx, 60*time.Second)
	dueJobs, err := r.manager.GetDueJobs(ctx)
	cancel()
	if err != nil {
		r.logger.Warn("Failed to check due jobs", map[string]any{"error": err.Error()})
		return
	}

	for _, job := range dueJobs {
		if runCtx.Err() != nil {
			return
		}
		// A previous run may have taken long enough for this schedule to change.
		ctx, cancel := context.WithTimeout(runCtx, 60*time.Second)
		current, err := r.manager.listJobs(ctx, "WHERE id = ? AND status = 'active' AND next_run_at = ?", job.ID, job.NextRunAt)
		cancel()
		if err != nil {
			r.logger.Warn("Failed to refresh due job", map[string]any{"job_id": job.ID, "error": err.Error()})
			continue
		}
		if len(current) > 0 {
			r.runJob(runCtx, current[0])
		}
	}
}

func (r *Runner) runJob(runCtx context.Context, job Job) {
	r.logger.Info("Executing scheduled job", map[string]any{"job_id": job.ID, "session_id": job.SessionID})

	runResult := job.TaskPrompt
	var hint string
	if job.Mode == ModeTask {
		started := time.Now()
		result, err := r.executeTask(runCtx, job)

		runResult = strings.TrimSpace(result)
		if err == nil && runResult == "" {
			err = errors.New("task returned no output")
		}
		if err != nil {
			r.logger.Error("Job execution failed", map[string]any{
				"job_id": job.ID, "duration": time.Since(started).String(), "error": err.Error(),
			})
			var errorLine string
			errorLine, hint = r.failureNotice(job, err)
			if runResult != "" {
				runResult += "\n\n"
			}
			runResult += errorLine
		}
	}
	if runCtx.Err() != nil {
		return
	}
	message := DeliveryPrefix + runResult + hint

	ctx, cancel := context.WithTimeout(runCtx, 10*time.Second)
	defer cancel()
	delivered, err := r.manager.recordDelivery(ctx, job, message, runResult, r.persistFn)
	if err != nil {
		r.logger.Error("Failed to record scheduled delivery", map[string]any{"job_id": job.ID, "error": err.Error()})
		return
	}

	if delivered && job.ChatID != 0 && r.notifyFn != nil {
		if err := r.notifyFn(job.ChatID, job.ThreadID, message); err != nil {
			r.logger.Warn("Failed to send Telegram notification for job", map[string]any{
				"job_id": job.ID,
				"error":  err.Error(),
			})
		}
	}
}

func (r *Runner) failureNotice(job Job, err error) (errorLine string, hint string) {
	persian := r.language != nil && strings.EqualFold(r.language(), "fa")
	timedOut := errors.Is(err, context.DeadlineExceeded)
	idle := errors.Is(err, ErrTaskIdle)
	if persian {
		errorLine = "خطا در اجرای برنامه: " + err.Error()
		if timedOut {
			errorLine = "زمان اجرای برنامه به پایان رسید."
		}
		if idle {
			errorLine = "برنامه به دلیل بی‌فعالیتی متوقف شد."
		}
		if job.IsRecurring {
			hint = "\n\nبرای توقف پیام‌های بعدی، در همین گفتگو به لیلی بفرستید:\n" +
				fmt.Sprintf("`برنامهٔ %s را متوقف کن.`", job.ID)
		}
		return errorLine, hint
	}
	errorLine = "Execution error: " + err.Error()
	if timedOut {
		errorLine = "Execution timed out."
	}
	if idle {
		errorLine = "Execution stopped after a period of inactivity."
	}
	if job.IsRecurring {
		hint = "\n\nTo stop future messages, send Lili this in the same conversation:\n" +
			fmt.Sprintf("`Pause schedule %s.`", job.ID)
	}
	return errorLine, hint
}

func (r *Runner) executeTask(ctx context.Context, job Job) (string, error) {
	timeouts := DefaultTimeouts()
	if r.timeouts != nil {
		timeouts = r.timeouts()
	}
	if lang, code, script := parseScriptTask(job.TaskPrompt); script && r.codeRunnerFn != nil {
		scriptCtx, cancel := context.WithTimeout(ctx, timeouts.Script)
		defer cancel()
		scriptCtx = context.WithValue(scriptCtx, directScriptKey{}, timeouts.Script)
		result, err := r.codeRunnerFn(scriptCtx, lang, code)
		if cause := context.Cause(scriptCtx); cause != nil {
			return result, cause
		}
		return result, err
	}

	ctx, stop := watchActivity(ctx, timeouts.Idle)
	defer stop()
	ctx = WithTelegramDestination(ctx, job.ChatID, job.ThreadID)
	run := job.runContext()
	run.ModelRequestTimeout = timeouts.ModelRequest
	result, err := r.processFn(WithRunContext(ctx, run), deliverySession(job.SessionID), job.TaskPrompt)
	if cause := context.Cause(ctx); cause != nil {
		return result, cause
	}
	return result, err
}
