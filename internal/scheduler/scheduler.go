package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/scheduler/jobname"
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
	EnabledToolsets     Toolsets            `json:"enabled_toolsets"`
	AllowBrowserProfile bool                `json:"-"`
	ID                  string              `json:"id"`
	SessionID           string              `json:"session_id"`
	Destination         channel.Destination `json:"destination"`
	Name                string              `json:"name,omitempty"`
	TaskPrompt          string              `json:"task_prompt"`
	ContextMode         ContextMode         `json:"context_mode"`
	Mode                Mode                `json:"mode"`
	CronExpr            string              `json:"cron_expr,omitempty"`
	RunAt               *time.Time          `json:"run_at,omitempty"`
	IsRecurring         bool                `json:"is_recurring"`
	Status              string              `json:"status"` // active, paused, completed
	LastRunAt           *time.Time          `json:"last_run_at,omitempty"`
	NextRunAt           *time.Time          `json:"next_run_at,omitempty"`
	LastResult          string              `json:"last_result,omitempty"`
	NotifyOnChange      bool                `json:"notify_on_change"`
	LastRunFailed       bool                `json:"last_run_failed"`
	LastDelivery        string              `json:"last_delivery,omitempty"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
}

const MaxNameLength = jobname.MaxLength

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

func (m *Manager) parseCron(expr string) (cron.Schedule, error) {
	// robfig/cron v3.0.1 slices up to the first space without checking it exists.
	if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		zone, fields, ok := strings.Cut(expr, " ")
		if !ok || strings.HasSuffix(zone, "=") || strings.TrimSpace(fields) == "" {
			return nil, errors.New("expected a time zone followed by a cron expression")
		}
	}
	return m.parser.Parse(expr)
}

// CreateReminder schedules a one-off reminder.
func (m *Manager) CreateReminder(ctx context.Context, sessionID string, text string, runAt time.Time) (*Job, error) {
	return m.Create(ctx, Job{SessionID: sessionID, TaskPrompt: text, Mode: ModeReminder, RunAt: &runAt})
}

// Create saves a new one-off or recurring job.
func (m *Manager) Create(ctx context.Context, job Job) (*Job, error) {
	now := time.Now().UTC()
	job.ID = uuid.New().String()
	explicitName := strings.TrimSpace(job.Name) != ""
	baseName := jobname.Normalize(job.Name)
	if explicitName && baseName == "" {
		return nil, errors.New("schedule name must contain a letter or number")
	}
	if !explicitName {
		baseName = jobname.FromPrompt(job.TaskPrompt, job.Mode == ModeTask)
	}
	if len([]rune(baseName)) > MaxNameLength {
		return nil, fmt.Errorf("schedule name must be at most %d characters", MaxNameLength)
	}
	job.SessionID = deliverySession(job.SessionID)
	if job.Destination.Channel == "" {
		job.Destination = channel.DestinationFromContext(ctx)
	}
	job.Status = "active"
	job.CreatedAt, job.UpdatedAt = now, now
	job.IsRecurring = job.CronExpr != ""

	if job.NotifyOnChange && (!job.IsRecurring || job.Mode != ModeTask) {
		return nil, errors.New("change notifications require a recurring task")
	}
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
		schedule, err := m.parseCron(job.CronExpr)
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

	selection, err := job.EnabledToolsets.databaseValue()
	if err != nil {
		return nil, err
	}
	if job.EnabledToolsets != nil && job.Mode != ModeTask {
		return nil, errors.New("only tasks use tools")
	}
	query := `
	INSERT INTO agent_schedules (
		id, session_id, channel, destination_chat, destination_topic, name, task_prompt, mode, context_mode, cron_expr, run_at,
		is_recurring, status, next_run_at, created_at, updated_at, notify_on_change, allow_browser_profile, enabled_toolsets
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(name) DO NOTHING`

	for number := 1; ; number++ {
		job.Name = jobname.Candidate(baseName, number)
		result, err := m.db.ExecContext(ctx, query, job.ID, job.SessionID, job.Destination.Channel, job.Destination.Chat, job.Destination.Topic, job.Name, job.TaskPrompt,
			job.Mode, job.ContextMode, job.CronExpr, job.RunAt, job.IsRecurring, job.Status, job.NextRunAt, now, now, job.NotifyOnChange, job.AllowBrowserProfile, selection)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("failed to create schedule: %w", err)
		}
		created, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if created == 1 {
			return &job, nil
		}
		if explicitName {
			return nil, fmt.Errorf("schedule name %q is already in use; choose a different name", job.Name)
		}
	}

}

// ListAll returns all scheduled jobs.
func (m *Manager) ListAll(ctx context.Context) ([]Job, error) {
	return m.listJobs(ctx, "ORDER BY created_at DESC, id")
}

func (m *Manager) Page(ctx context.Context, limit, offset int) ([]Job, error) {
	return m.listJobs(ctx, "ORDER BY created_at DESC, id LIMIT ? OFFSET ?", limit, offset)
}

// ListInSession returns scheduled jobs belonging to the originating conversation.
func (m *Manager) ListInSession(ctx context.Context, sessionID string) ([]Job, error) {
	return m.listJobs(ctx, "WHERE session_id = ? ORDER BY created_at DESC, id", sessionID)
}

// Find selects a unique name or ID, optionally within one conversation.
func (m *Manager) Find(ctx context.Context, sessionID, id, name string) ([]Job, error) {
	if id != "" {
		return m.listJobs(ctx, "WHERE id = ? AND (? = '' OR session_id = ?)", id, sessionID, sessionID)
	}
	return m.listJobs(ctx, "WHERE name = ? AND (? = '' OR session_id = ?)", jobname.Normalize(name), sessionID, sessionID)
}

func (m *Manager) listJobs(ctx context.Context, clause string, args ...any) ([]Job, error) {
	query := `
	SELECT id, session_id, channel, destination_chat, destination_topic, name, task_prompt, mode, context_mode, COALESCE(cron_expr, ''), run_at,
	       is_recurring, status, last_run_at, next_run_at, COALESCE(last_result, ''), created_at, updated_at, notify_on_change, last_run_failed, last_delivery, allow_browser_profile, enabled_toolsets
	FROM agent_schedules ` + clause

	rows, err := m.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		var j Job
		var selection sql.NullString
		err := rows.Scan(
			&j.ID, &j.SessionID, &j.Destination.Channel, &j.Destination.Chat, &j.Destination.Topic, &j.Name, &j.TaskPrompt, &j.Mode, &j.ContextMode, &j.CronExpr,
			&j.RunAt, &j.IsRecurring, &j.Status, &j.LastRunAt, &j.NextRunAt, &j.LastResult,
			&j.CreatedAt, &j.UpdatedAt, &j.NotifyOnChange, &j.LastRunFailed, &j.LastDelivery, &j.AllowBrowserProfile, &selection,
		)
		if err != nil {
			return nil, err
		}
		if selection.Valid {
			if err := json.Unmarshal([]byte(selection.String), &j.EnabledToolsets); err != nil || j.EnabledToolsets == nil {
				return nil, errors.New("invalid stored toolsets")
			}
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

// UpdateNotifications changes how a recurring task reports its next result.
func (m *Manager) UpdateNotifications(ctx context.Context, id, sessionID string, changesOnly bool) error {
	result, err := m.db.ExecContext(ctx, `UPDATE agent_schedules SET notify_on_change=?, updated_at=?
 WHERE id=? AND (?='' OR session_id=?) AND is_recurring=1 AND mode='task'`,
		changesOnly, time.Now().UTC(), id, sessionID, sessionID)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated == 0 {
		return errors.New("no matching recurring task")
	}
	return err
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

func (m *Manager) recordDelivery(ctx context.Context, job Job, message, runResult string, failed bool, now time.Time, persist persistDeliveryFunc) (bool, error) {
	status := "completed"
	var nextRun *time.Time

	if job.IsRecurring {
		schedule, err := m.parseCron(job.CronExpr)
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

	// Compare with the last acknowledged result in the same transaction that
	// advances the schedule. A lost or unconfirmed send must not silence the next check.
	const query = `
	UPDATE agent_schedules
	SET status = ?, last_run_at = ?, next_run_at = ?, updated_at = ?,
	    last_delivery = CASE
	        WHEN notify_on_change AND last_delivery IN ('sent', 'unchanged')
	             AND last_run_failed = ? AND last_result = ? THEN 'unchanged'
	        ELSE 'pending'
	    END,
	    last_run_failed = ?, last_result = ?
	WHERE id = ? AND status = 'active' AND next_run_at = ?
	RETURNING last_delivery`
	var delivery string
	err = tx.QueryRowContext(ctx, query, status, now, nextRun, now, failed, runResult, failed, runResult, job.ID, job.NextRunAt).Scan(&delivery)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if delivery == "unchanged" {
		return false, tx.Commit()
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
	onDelivered  func(string)
	manager      *Manager
	logger       *logger.Logger
	processFn    func(ctx context.Context, sessionID, taskPrompt string) (string, error)
	codeRunnerFn func(ctx context.Context, lang, code string) (string, error)
	language     func() string
	timeouts     func() Timeouts
	persistFn    persistDeliveryFunc
	routes       channel.Sender
	runContext   context.Context
	cancelRun    context.CancelFunc
	runningJobs  map[string]bool
	manualRuns   map[string]bool
	mu           sync.Mutex
	isRunning    bool
}

func (r *Runner) SetCodeRunner(fn func(ctx context.Context, lang, code string) (string, error)) {
	r.codeRunnerFn = fn
}

// OnDelivered installs a hook before startup. It runs only after the history transaction commits.
func (r *Runner) OnDelivered(fn func(string)) { r.onDelivered = fn }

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
	routes channel.Sender,
) *Runner {
	return &Runner{
		manager:     mgr,
		logger:      log,
		processFn:   processFn,
		persistFn:   persistFn,
		routes:      routes,
		runningJobs: make(map[string]bool),
		manualRuns:  make(map[string]bool),
	}
}

func (r *Runner) Start() {
	r.mu.Lock()
	if r.isRunning {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(context.Background())
	r.runContext = runCtx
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

func (r *Runner) releaseJob(id string) {
	r.mu.Lock()
	delete(r.runningJobs, id)
	r.mu.Unlock()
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
	r.mu.Lock()
	if runCtx.Err() != nil || r.runningJobs[job.ID] {
		r.mu.Unlock()
		return
	}
	r.runningJobs[job.ID] = true
	r.mu.Unlock()
	defer r.releaseJob(job.ID)
	r.executeJob(runCtx, job, "")
}

func (r *Runner) executeJob(runCtx context.Context, job Job, manualID string) {
	manual := manualID != ""
	r.logger.Info("Executing scheduled job", map[string]any{"job_id": job.ID, "session_id": job.SessionID, "manual": manual})

	runResult := job.TaskPrompt
	var hint string
	var failed bool
	if job.Mode == ModeTask {
		started := time.Now()
		result, err := r.executeTask(runCtx, job)

		runResult = strings.TrimSpace(result)
		if err == nil && runResult == "" {
			err = errors.New("task returned no output")
		}
		if err != nil {
			failed = true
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
	message := strings.TrimSpace(runResult) + hint + DeliveryFooter + job.Name

	ctx, cancel := context.WithTimeout(runCtx, 10*time.Second)
	defer cancel()
	if manual {
		if err := r.completeManualRun(ctx, manualID, runResult, failed); err != nil {
			r.logger.Error("Failed to save manual schedule output", map[string]any{"run_id": manualID, "error": err.Error()})
		}
		r.deliverManual(ctx, job, message)
		return
	}
	checkedAt := time.Now().UTC()
	delivered, err := r.manager.recordDelivery(ctx, job, message, runResult, failed, checkedAt, r.persistFn)
	if err != nil {
		r.logger.Error("Failed to record scheduled delivery", map[string]any{"job_id": job.ID, "error": err.Error()})
		return
	}

	if !delivered {
		return
	}
	if r.onDelivered != nil {
		r.onDelivered(deliverySession(job.SessionID))
	}
	state := "sent"
	if err := r.routes.Send(runCtx, job.Destination, message); err != nil {
		state = "failed"
		r.logger.Warn("Failed to send channel notification for job", map[string]any{"job_id": job.ID, "error": err.Error()})
	}
	// A late response cannot overwrite a newer check.
	ackCtx, stop := context.WithTimeout(runCtx, 10*time.Second)
	defer stop()
	const ack = `UPDATE agent_schedules SET last_delivery = ?
		WHERE id = ? AND last_run_at = ? AND last_delivery = 'pending'`
	if _, err := r.manager.db.ExecContext(ackCtx, ack, state, job.ID, checkedAt); err != nil {
		r.logger.Warn("Failed to record schedule notification status", map[string]any{"job_id": job.ID, "error": err.Error()})
	}
}

// A manual check always reports its result, while preserving the previous
// regular result and delivery state used by context and change notifications.
func (r *Runner) deliverManual(ctx context.Context, job Job, message string) {
	lang := "en"
	if r.language != nil {
		lang = r.language()
	}
	message = locale.Text(lang, locale.ScheduleManualRun) + "\n\n" + message
	if err := r.persistManual(ctx, job, message); err != nil {
		r.logger.Error("Failed to record manual schedule result", map[string]any{"job_id": job.ID, "error": err.Error()})
		return
	}
	if r.onDelivered != nil {
		r.onDelivered(deliverySession(job.SessionID))
	}
	if err := r.routes.Send(ctx, job.Destination, message); err != nil {
		r.logger.Warn("Failed to send manual schedule result", map[string]any{"job_id": job.ID, "error": err.Error()})
	}
}

func (r *Runner) persistManual(ctx context.Context, job Job, message string) error {
	tx, err := r.manager.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.persistFn(ctx, tx, deliverySession(job.SessionID), message); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Runner) failureNotice(job Job, err error) (errorLine string, hint string) {
	lang := "en"
	if r.language != nil {
		lang = r.language()
	}
	errorLine = locale.Text(lang, locale.ScheduleExecutionError) + err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		errorLine = locale.Text(lang, locale.ScheduleTimedOut)
	}
	if errors.Is(err, ErrTaskIdle) {
		errorLine = locale.Text(lang, locale.ScheduleIdle)
	}
	if job.IsRecurring {
		hint = fmt.Sprintf(locale.Text(lang, locale.ScheduleStopHint), job.Name)
	}

	return errorLine, hint
}

func (r *Runner) executeTask(ctx context.Context, job Job) (string, error) {
	timeouts := DefaultTimeouts()
	if r.timeouts != nil {
		timeouts = r.timeouts()
	}
	if lang, code, script := parseScriptTask(job.TaskPrompt); script && r.codeRunnerFn != nil {
		if !job.EnabledToolsets.Allows("run_code") {
			return "", errors.New("scheduled script requires the code toolset")
		}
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
	ctx = channel.WithDestination(ctx, job.Destination)
	run := job.runContext()
	run.ModelRequestTimeout = timeouts.ModelRequest
	result, err := r.processFn(WithRunContext(ctx, run), deliverySession(job.SessionID), job.TaskPrompt)
	if cause := context.Cause(ctx); cause != nil {
		return result, cause
	}
	return result, err
}
