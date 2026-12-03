package scheduler

import (
	"context"
	"database/sql"
	"fmt"

	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"

	_ "modernc.org/sqlite"
)

func TestRunnerDeliversReminderToOriginWithoutRunningTask(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}

	runAt := time.Now().UTC().Add(-time.Minute)
	_, err = db.Exec("CREATE TABLE deliveries (session_id TEXT NOT NULL, message TEXT NOT NULL)")
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(db)
	_, err = manager.CreateReminder(ctx, "agent-scheduled", "Call Mina", runAt)
	require.NoError(t, err)
	if _, err := manager.CreateReminder(WithDestination(ctx, Destination{"telegram", "-100123456", "42"}), "tg:-100123456:topic:42", "python: pick up the Python book", runAt); err != nil {
		t.Fatal(err)
	}

	// IDs are opaque to the scheduler; other adapters can use nonnumeric threads.
	newChannel := Destination{Channel: "example", Chat: "team/general", Topic: "planning"}
	_, err = manager.CreateReminder(WithDestination(ctx, newChannel), "example-session", "Review plan", runAt)
	require.NoError(t, err)
	_, err = manager.CreateReminder(ctx, "chat-web", "Read notes", runAt)
	require.NoError(t, err)
	notifications := 0
	var chatID string
	var threadID string
	var notification string
	runner := NewRunner(manager, logger.NewDefault(),
		func(context.Context, string, string) (string, error) {
			t.Fatal("the model ran for a plain reminder")
			return "", nil
		},
		func(ctx context.Context, tx *sql.Tx, sessionID, message string) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO deliveries VALUES (?, ?)", sessionID, message)
			return err
		},
		Routes{"example": func(_ context.Context, d Destination, message string) error {
			require.Equal(t, newChannel, d)
			require.Equal(t, "⏰ Review plan", message)
			notifications++
			return nil
		}, "telegram": func(_ context.Context, d Destination, message string) error {
			notifications++
			chatID, threadID, notification = d.Chat, d.Topic, message
			return nil
		}},
	)
	runner.SetCodeRunner(func(context.Context, string, string) (string, error) {
		t.Fatal("plain reminder text executed as code")
		return "", nil
	})
	runner.checkDueJobs(ctx)
	runner.checkDueJobs(ctx)

	require.Equal(t, 2, notifications)
	want := map[string]string{
		"example-session": "⏰ Review plan", "chat-web": "⏰ Read notes",
		"tg:-100123456:topic:42": "⏰ python: pick up the Python book",
		"web-default":            "⏰ Call Mina",
	}
	rows, err := db.Query("SELECT session_id, message FROM deliveries")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var sessionID, message string
		if err := rows.Scan(&sessionID, &message); err != nil {
			t.Fatal(err)
		}
		if want[sessionID] != message {
			t.Fatalf("unexpected delivery %q in %q", message, sessionID)
		}
		delete(want, sessionID)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("missing deliveries: %v", want)
	}
	if chatID != "-100123456" || threadID != "42" || notification != "⏰ python: pick up the Python book" {
		t.Fatalf("wrong Telegram notification: %s %s %q", chatID, threadID, notification)
	}
}

func TestRecurringFailureIncludesPauseInstructionsInDelivery(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	manager := NewManager(db)
	job, err := manager.Create(ctx, Job{
		SessionID: "tg:42", Destination: Destination{"telegram", "42", ""}, Mode: ModeTask, ContextMode: ContextBoth,
		TaskPrompt: "Check the forecast", CronExpr: "*/5 * * * *",
	})
	require.NoError(t, err)

	var history, telegram string
	var runs []RunContext
	runner := NewRunner(manager, logger.NewDefault(),
		func(ctx context.Context, _, _ string) (string, error) {
			runs = append(runs, RunContextFrom(ctx))
			_, hasTotalDeadline := ctx.Deadline()
			require.False(t, hasTotalDeadline)
			return "Partial output", fmt.Errorf("model request: %w", context.DeadlineExceeded)
		},
		func(_ context.Context, _ *sql.Tx, sessionID, message string) error {
			require.Equal(t, "tg:42", sessionID)
			history = message
			return nil
		},
		Routes{"telegram": func(_ context.Context, _ Destination, message string) error {
			telegram = message
			return nil
		}},
	)
	runner.runJob(ctx, *job)
	require.Contains(t, history, "Partial output")
	require.NotContains(t, history, job.TaskPrompt)
	require.Contains(t, history, "Execution timed out")
	require.Contains(t, history, "Pause schedule "+job.ID)
	require.Equal(t, telegram, history)
	jobs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, ContextBoth, jobs[0].ContextMode)
	runner.runJob(ctx, jobs[0])
	require.Len(t, runs, 2)
	require.True(t, runs[0].Conversation)
	require.Empty(t, runs[0].PreviousResult)
	require.Contains(t, runs[1].PreviousResult, "Partial output")
	require.Contains(t, runs[1].PreviousResult, "Execution timed out")
	require.NotContains(t, runs[1].PreviousResult, "Pause schedule")
}

func TestRunnerSkipsDueTaskPausedWhileEarlierTaskRuns(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	manager := NewManager(db)
	firstAt := time.Now().UTC().Add(-time.Minute)
	secondAt := firstAt.Add(time.Second)
	_, err = manager.Create(ctx, Job{SessionID: "web-default", Mode: ModeTask, TaskPrompt: "First task", RunAt: &firstAt})
	require.NoError(t, err)
	second, err := manager.Create(ctx, Job{SessionID: "web-default", Mode: ModeTask, TaskPrompt: "Second task", RunAt: &secondAt})
	require.NoError(t, err)

	var executed []string
	runner := NewRunner(manager, logger.NewDefault(),
		func(ctx context.Context, _, task string) (string, error) {
			executed = append(executed, task)
			if task == "First task" {
				require.NoError(t, manager.PauseInSession(ctx, "web-default", second.ID))
			}
			return "Done", nil
		},
		func(context.Context, *sql.Tx, string, string) error { return nil },
		nil,
	)
	runner.checkDueJobs(ctx)

	require.Equal(t, []string{"First task"}, executed)
}
