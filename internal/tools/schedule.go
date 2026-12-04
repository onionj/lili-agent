package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/onionj/lili-agent/internal/scheduler"
)

type scheduleManagementKey struct{}

// WithScheduleManagement grants an authenticated administrator access to
// schedules across conversations. Ordinary turns stay scoped to their chat.
func WithScheduleManagement(ctx context.Context) context.Context {
	return context.WithValue(ctx, scheduleManagementKey{}, true)
}

type ScheduleTool struct {
	manager *scheduler.Manager
}

func NewScheduleTool(mgr *scheduler.Manager) *ScheduleTool {
	return &ScheduleTool{manager: mgr}
}

func (t *ScheduleTool) Name() string {
	return "schedule_task"
}

func (t *ScheduleTool) Description() string {
	return "Schedules reminder messages or tool-running tasks in the current conversation. Use create_reminder to send a reminder once, create_task to run a task once, or create_cron for either on a recurring schedule. To stop a schedule by name, call pause with name directly. Authorized administrators can look up or pause a named schedule from another conversation."
}

func (t *ScheduleTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"create_reminder", "create_task", "create_cron", "list", "pause", "set_context", "delete"},
				"description": "The scheduling action to perform",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Use a short unique name such as daily-briefing. The name is shown in deliveries and can identify the schedule in list, pause, set_context or delete.",
			},
			"task_prompt": map[string]any{
				"type":        "string",
				"description": "Exact reminder text in the user’s language, or the instructions for a task to execute when triggered",
			},
			"delay_minutes": map[string]any{
				"type":        "integer",
				"description": "For create_reminder and create_task: Minutes from now to trigger (e.g. 30 for in half an hour)",
			},
			"cron_expression": map[string]any{
				"type":        "string",
				"description": "For create_cron: Standard 5-field cron expression (e.g. '0 9 * * *' for every day at 9am, '0 0 * * 1' for every Monday)",
			},
			"cron_mode": map[string]any{
				"type":        "string",
				"enum":        []string{"reminder", "task"},
				"description": "For create_cron: Use reminder for user-facing reminder text, or task (the default) to execute instructions",
			},
			"context_mode": map[string]any{
				"type":        "string",
				"enum":        []scheduler.ContextMode{scheduler.ContextIsolated, scheduler.ContextConversation, scheduler.ContextPreviousRun, scheduler.ContextBoth},
				"description": "Optional context for model tasks: isolated (default), recent conversation, previous result, or both. Use only when the user requests that context.",
			},
			"schedule_id": map[string]any{
				"type":        "string",
				"description": "Optional internal schedule ID for pause, set_context or delete. A schedule name can be provided instead.",
			},
		},
		"required": []string{"action"},
	}
}

func (t *ScheduleTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Action         string                `json:"action"`
		Name           string                `json:"name"`
		TaskPrompt     string                `json:"task_prompt"`
		DelayMinutes   int                   `json:"delay_minutes"`
		CronExpression string                `json:"cron_expression"`
		CronMode       scheduler.Mode        `json:"cron_mode"`
		ContextMode    scheduler.ContextMode `json:"context_mode"`
		ScheduleID     string                `json:"schedule_id"`
	}

	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	action := strings.ToLower(args.Action)
	sessionID := scheduler.SessionFromContext(ctx)
	if sessionID == "" {
		sessionID = scheduler.DefaultSessionID
	}
	args.TaskPrompt = strings.TrimSpace(args.TaskPrompt)
	args.Name = strings.TrimSpace(args.Name)
	args.CronExpression = strings.TrimSpace(args.CronExpression)

	switch action {
	case "create_reminder", "create_task":
		if args.TaskPrompt == "" {
			return "", fmt.Errorf("task_prompt is required")
		}
		if args.DelayMinutes <= 0 {
			args.DelayMinutes = 10 // default 10 minutes
		}
		runAt := time.Now().UTC().Add(time.Duration(args.DelayMinutes) * time.Minute)
		mode := scheduler.ModeReminder
		if action == "create_task" {
			mode = scheduler.ModeTask
		}
		job, err := t.manager.Create(ctx, scheduler.Job{
			SessionID: sessionID, Name: args.Name,
			TaskPrompt: args.TaskPrompt, Mode: mode, ContextMode: args.ContextMode, RunAt: &runAt,
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Scheduled %s for %d minutes from now (at %s UTC). Schedule name: %s. Schedule ID: %s",
			mode, args.DelayMinutes, runAt.Format("15:04"), job.Name, job.ID), nil

	case "create_cron":
		if args.TaskPrompt == "" || args.CronExpression == "" {
			return "", fmt.Errorf("both task_prompt and cron_expression are required")
		}
		mode := args.CronMode
		if mode == "" {
			mode = scheduler.ModeTask
		}
		job, err := t.manager.Create(ctx, scheduler.Job{
			SessionID: sessionID, Name: args.Name,
			TaskPrompt: args.TaskPrompt, Mode: mode, ContextMode: args.ContextMode, CronExpr: args.CronExpression,
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Scheduled recurring %s for cron expression %q. Next run: %s UTC. Schedule name: %s. Schedule ID: %s",
			mode, args.CronExpression, job.NextRunAt.UTC().Format("2006-01-02 15:04"), job.Name, job.ID), nil

	case "list":
		jobs, err := t.matchSchedules(ctx, sessionID, "", args.Name)
		if err != nil {
			return "", err
		}
		if len(jobs) == 0 {
			return "هیچ تسک یا یادآوری زمان‌بندی‌شده‌ای ثبت نشده است.", nil
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("تعداد %d وظیفه زمان‌بندی‌شده ثبت است:\n\n", len(jobs)))
		for i, j := range jobs {
			next := "ندارد"
			if j.NextRunAt != nil {
				next = j.NextRunAt.Format("2006-01-02 15:04")
			}
			details := j.TaskPrompt
			if j.Name != "" && j.Name != details {
				details = j.Name + " — " + details
			}
			sb.WriteString(fmt.Sprintf("%d. [%s] %s | وضعیت: %s | اجرای بعدی: %s | زمینه: %s | شناسه: %s\n",
				i+1, j.CronExpr, details, j.Status, next, j.ContextMode, j.ID))
		}
		return sb.String(), nil

	case "set_context", "pause", "delete":
		id := strings.TrimSpace(args.ScheduleID)
		if id == "" && args.Name == "" {
			return "", fmt.Errorf("provide the schedule name or ID")
		}
		if action == "set_context" && args.ContextMode == "" {
			return "", fmt.Errorf("context_mode is required")
		}
		var jobs []scheduler.Job
		var err error
		if action == "pause" {
			jobs, err = t.matchSchedules(ctx, sessionID, id, args.Name)
		} else {
			jobs, err = t.manager.Find(ctx, sessionID, id, args.Name)
		}
		if err != nil {
			return "", err
		}
		if len(jobs) == 0 {
			return "", fmt.Errorf("no matching schedule is accessible from this chat")
		}
		job := jobs[0]
		switch action {
		case "pause":
			if err := t.manager.PauseInSession(ctx, job.SessionID, job.ID); err != nil {
				return "", err
			}
			return fmt.Sprintf("Schedule %q is paused. Schedule ID: %s", job.Name, job.ID), nil
		case "set_context":
			if err := t.manager.UpdateContext(ctx, job.ID, sessionID, args.ContextMode); err != nil {
				return "", err
			}
			return fmt.Sprintf("Schedule %q now uses context mode %s.", job.Name, args.ContextMode), nil
		case "delete":
			if err := t.manager.DeleteInSession(ctx, sessionID, job.ID); err != nil {
				return "", err
			}
			return fmt.Sprintf("Schedule %q was deleted.", job.Name), nil
		}

	default:
	}
	return "", fmt.Errorf("unknown action %q", args.Action)
}

// An unfiltered list remains local to the current conversation.
func (t *ScheduleTool) matchSchedules(ctx context.Context, sessionID, id, name string) ([]scheduler.Job, error) {
	if id == "" && name == "" {
		return t.manager.ListInSession(ctx, sessionID)
	}
	if admin, _ := ctx.Value(scheduleManagementKey{}).(bool); admin {
		sessionID = ""
	}
	return t.manager.Find(ctx, sessionID, id, name)
}
