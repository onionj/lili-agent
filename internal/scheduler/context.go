package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type ContextMode string

const (
	ContextIsolated     ContextMode = "isolated"
	ContextConversation ContextMode = "conversation"
	ContextPreviousRun  ContextMode = "previous_run"
	ContextBoth         ContextMode = "conversation_and_previous_run"
)

const (
	DeliveryPrefix = "⏰ "
	DeliveryFooter = "\n\n" + DeliveryPrefix
)

type RunContext struct {
	EnabledToolsets     Toolsets
	AllowBrowserProfile bool
	JobID               string
	JobName             string
	Conversation        bool
	PreviousResult      string
	ModelRequestTimeout time.Duration
}

type directScriptKey struct{}

// DirectScriptTimeout returns the separate budget of a directly scheduled script.
func DirectScriptTimeout(ctx context.Context) (time.Duration, bool) {
	timeout, ok := ctx.Value(directScriptKey{}).(time.Duration)
	return timeout, ok
}

type runContextKey struct{}

func WithRunContext(ctx context.Context, run RunContext) context.Context {
	return context.WithValue(ctx, runContextKey{}, run)
}

func RunContextFrom(ctx context.Context) RunContext {
	run, _ := ctx.Value(runContextKey{}).(RunContext)
	return run
}

func (job Job) runContext() RunContext {
	run := RunContext{EnabledToolsets: job.EnabledToolsets, JobID: job.ID, JobName: job.Name, AllowBrowserProfile: job.AllowBrowserProfile, Conversation: job.ContextMode == ContextConversation || job.ContextMode == ContextBoth}
	if job.LastRunAt != nil && (job.ContextMode == ContextPreviousRun || job.ContextMode == ContextBoth) {
		run.PreviousResult = job.LastResult
	}
	return run
}

func parseScriptTask(prompt string) (language, code string, ok bool) {
	lang, body, found := strings.Cut(strings.TrimSpace(prompt), ":")
	if !found {
		return "", "", false
	}
	switch lang {
	case "code":
		return "bash", strings.TrimSpace(body), true
	case "python", "bash", "sh":
		return lang, strings.TrimSpace(body), true
	default:
		return "", "", false
	}
}

func (job Job) SupportsContext() bool {
	_, _, script := parseScriptTask(job.TaskPrompt)
	return job.Mode == ModeTask && !script
}

func validateContextMode(mode ContextMode, job Job) error {
	switch mode {
	case ContextIsolated:
		return nil
	case ContextConversation, ContextPreviousRun, ContextBoth:
		if !job.SupportsContext() {
			return errors.New("optional context is available only for tasks that use the model")
		}
		return nil
	default:
		return fmt.Errorf("unknown schedule context mode %q", mode)
	}
}

// UpdateContext changes the input used by future runs. A nonempty session ID
// scopes the update to the conversation that owns the schedule.
func (m *Manager) UpdateContext(ctx context.Context, id, sessionID string, mode ContextMode) error {
	const scope = " WHERE id = @id AND (@session = '' OR session_id = @session)"
	idArg, sessionArg := sql.Named("id", id), sql.Named("session", sessionID)
	var job Job
	err := m.db.QueryRowContext(ctx, "SELECT mode, task_prompt FROM agent_schedules"+scope, idArg, sessionArg).Scan(&job.Mode, &job.TaskPrompt)
	if err != nil {
		return err
	}
	if err := validateContextMode(mode, job); err != nil {
		return err
	}
	result, err := m.db.ExecContext(ctx, "UPDATE agent_schedules SET context_mode = @mode, updated_at = @now"+scope,
		sql.Named("mode", mode), sql.Named("now", time.Now().UTC()), idArg, sessionArg)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated == 0 {
		return sql.ErrNoRows
	}
	return err
}
