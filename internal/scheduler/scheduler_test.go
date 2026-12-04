package scheduler

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/channel"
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
	if _, err := manager.CreateReminder(channel.WithDestination(ctx, channel.Destination{Channel: "telegram", Chat: "-100123456", Topic: "42"}), "tg:-100123456:topic:42", "python: pick up the Python book", runAt); err != nil {
		t.Fatal(err)
	}

	// IDs are opaque to the scheduler; other adapters can use nonnumeric threads.
	newChannel := channel.Destination{Channel: "example", Chat: "team/general", Topic: "planning"}
	_, err = manager.Create(channel.WithDestination(ctx, newChannel), Job{SessionID: "example-session", Name: "Planning review", TaskPrompt: "Review plan", Mode: ModeReminder, RunAt: &runAt})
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
		testRegistry(t, testAdapter{"example", func(_ context.Context, d channel.Destination, message string) error {
			require.Equal(t, newChannel, d)
			require.Equal(t, "Review plan\n\n⏰ planning-review", message)
			notifications++
			return nil
		}}, testAdapter{"telegram", func(_ context.Context, d channel.Destination, message string) error {
			notifications++
			chatID, threadID, notification = d.Chat, d.Topic, message
			return nil
		}}),
	)
	runner.SetCodeRunner(func(context.Context, string, string) (string, error) {
		t.Fatal("plain reminder text executed as code")
		return "", nil
	})
	runner.checkDueJobs(ctx)
	runner.checkDueJobs(ctx)

	require.Equal(t, 2, notifications)
	want := map[string]string{
		"example-session": "Review plan\n\n⏰ planning-review", "chat-web": "Read notes\n\n⏰ read-notes",
		"tg:-100123456:topic:42": "python: pick up the Python book\n\n⏰ python-pick-up-the-python-book",
		"web-default":            "Call Mina\n\n⏰ call-mina",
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
	if chatID != "-100123456" || threadID != "42" || notification != "python: pick up the Python book\n\n⏰ python-pick-up-the-python-book" {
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
		SessionID: "tg:42", Destination: channel.Destination{Channel: "telegram", Chat: "42"}, Mode: ModeTask, ContextMode: ContextBoth,
		Name: "Weather report", TaskPrompt: "Check the forecast", CronExpr: "*/5 * * * *",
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
		testRegistry(t, testAdapter{"telegram", func(_ context.Context, _ channel.Destination, message string) error {
			telegram = message
			return nil
		}}),
	)
	runner.runJob(ctx, *job)
	require.Contains(t, history, "Partial output")
	require.NotContains(t, history, job.TaskPrompt)
	require.Contains(t, history, "Execution timed out")
	require.Contains(t, history, "Pause schedule "+job.Name)
	require.True(t, strings.HasSuffix(history, "\n\n⏰ weather-report"))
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
		channel.NewRegistry(),
	)
	runner.checkDueJobs(ctx)

	require.Equal(t, []string{"First task"}, executed)
}

type testAdapter struct {
	id   string
	send func(context.Context, channel.Destination, string) error
}

func (a testAdapter) ChannelID() string { return a.id }
func (a testAdapter) SendNotification(ctx context.Context, d channel.Destination, m string) error {
	return a.send(ctx, d, m)
}
func testRegistry(t *testing.T, adapters ...testAdapter) *channel.Registry {
	t.Helper()
	r := channel.NewRegistry()
	for _, a := range adapters {
		require.NoError(t, r.Register(a))
	}
	return r
}

func TestLegacySchedulesDeliverAfterUpgrade(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, m := range migrations.GetAll() {
		if m.GetVersion() > "007" {
			break
		}
		require.NoError(t, m.Up(ctx, db, &envs.Env{}))
	}
	due := time.Now().UTC().Add(-time.Minute)
	for _, old := range []struct {
		id     string
		chat   int64
		topic  int
		status string
		cron   string
	}{
		{"web-default", 0, 0, "active", ""}, {"tg:-99:topic:12", -99, 12, "active", "@hourly"}, {"tg:37", 37, 0, "paused", ""}, {"finished", 0, 0, "completed", ""},
	} {
		_, err = db.ExecContext(ctx, `INSERT INTO agent_schedules(id,session_id,chat_id,thread_id,task_prompt,mode,cron_expr,is_recurring,status,next_run_at,last_result,created_at,updated_at) VALUES(?,?,?,?,?,'reminder',?,?,?,?,?,?,?)`, old.id, old.id, old.chat, old.topic, "fixture", old.cron, old.cron != "", old.status, due, "previous", due, due)
		require.NoError(t, err)
	}
	for _, m := range migrations.GetAll() {
		if m.GetVersion() > "007" {
			require.NoError(t, m.Up(ctx, db, &envs.Env{}))
		}
	}
	mgr := NewManager(db)
	var sessions []string
	var sent []channel.Destination
	runner := NewRunner(mgr, logger.NewDefault(), nil, func(_ context.Context, _ *sql.Tx, id, msg string) error {
		require.True(t, strings.HasPrefix(msg, "fixture"+DeliveryFooter+"fixture"))
		sessions = append(sessions, id)
		return nil
	}, testRegistry(t, testAdapter{"telegram", func(_ context.Context, d channel.Destination, _ string) error { sent = append(sent, d); return nil }}))
	runner.checkDueJobs(ctx)
	runner.checkDueJobs(ctx)
	require.ElementsMatch(t, []string{"web-default", "tg:-99:topic:12"}, sessions)
	require.Equal(t, []channel.Destination{{Channel: "telegram", Chat: "-99", Topic: "12"}}, sent)
	jobs, err := mgr.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 4)
	for _, j := range jobs {
		switch j.ID {
		case "web-default":
			require.Equal(t, "completed", j.Status)
		case "tg:-99:topic:12":
			require.Equal(t, "active", j.Status)
			require.NotNil(t, j.NextRunAt)
			require.True(t, j.NextRunAt.After(time.Now()))
		case "tg:37":
			require.Equal(t, "paused", j.Status)
			require.Equal(t, "previous", j.LastResult)
		case "finished":
			require.Equal(t, "completed", j.Status)
			require.Equal(t, "previous", j.LastResult)
		}
	}
}
