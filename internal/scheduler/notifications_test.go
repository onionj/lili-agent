package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestChangeNotificationsSurviveRestartAndDeliveryFailure(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	dest := channel.Destination{Channel: "telegram", Chat: "-123", Topic: "42"}
	job, err := NewManager(db).Create(ctx, Job{
		SessionID: "tg:-123:topic:42", Destination: dest, Name: "watch", Mode: ModeTask,
		CronExpr: "@hourly", TaskPrompt: "bash: check", NotifyOnChange: true,
	})
	require.NoError(t, err)
	var sent, stored, updates, checks int
	for index, step := range []struct {
		output          string
		broken, offline bool
		state           string
		messages        int
	}{
		{"A", false, false, "sent", 1},
		{" A\n", false, false, "unchanged", 1},
		{"A", false, false, "unchanged", 1},
		{"B", false, true, "failed", 2},
		{"B", false, false, "sent", 3},
		{"B", false, false, "unchanged", 3},
		{"", true, false, "sent", 4},
		{"", true, false, "unchanged", 4},
		{"B", false, false, "sent", 5},
		{"A", false, false, "sent", 6},
	} {
		manager := NewManager(db)
		_, err = db.Exec("UPDATE agent_schedules SET next_run_at=?", time.Now().UTC().Add(-time.Minute))
		require.NoError(t, err)
		runner := NewRunner(manager, logger.NewDefault(), nil, func(_ context.Context, _ *sql.Tx, id, message string) error {
			require.Equal(t, job.SessionID, id)
			require.Contains(t, message, DeliveryFooter+job.Name)
			stored++
			return nil
		}, testRegistry(t, testAdapter{"telegram", func(_ context.Context, d channel.Destination, _ string) error {
			require.Equal(t, dest, d)
			sent++
			if step.offline {
				return errors.New("offline")
			}
			return nil
		}}))
		runner.OnDelivered(func(string) { updates++ })
		runner.SetCodeRunner(func(context.Context, string, string) (string, error) {
			checks++
			if step.broken {
				return "", errors.New("source unavailable")
			}
			return step.output, nil
		})
		runner.checkDueJobs(ctx)
		runner.checkDueJobs(ctx)
		jobs, err := manager.ListAll(ctx)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.True(t, jobs[0].NotifyOnChange)
		require.Equal(t, step.state, jobs[0].LastDelivery)
		require.Equal(t, step.broken, jobs[0].LastRunFailed)
		require.Equal(t, index+1, checks)
		require.Equal(t, step.messages, sent)
		require.Equal(t, sent, stored)
		require.Equal(t, sent, updates)
	}
}

func TestMalformedCronZoneIsRejected(t *testing.T) {
	for _, expr := range []string{"TZ=UTC", "CRON_TZ=Europe/Paris", "TZ= 1 1 * * *"} {
		_, err := NewManager(nil).Create(t.Context(), Job{Mode: ModeTask, CronExpr: expr, TaskPrompt: "check"})
		require.Error(t, err)
	}
}

func TestRunNowUsesOriginalPermissionsAndKeepsCronCadence(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	mgr := NewManager(db)
	dest := channel.Destination{Channel: "telegram", Chat: "-123", Topic: "42"}
	job, err := mgr.Create(ctx, Job{
		Name: "debug-cron", SessionID: "tg:-123:topic:42", Destination: dest, Mode: ModeTask,
		CronExpr: "0 0 * * *", TaskPrompt: "Test the workflow", EnabledToolsets: Toolsets{"web"}, NotifyOnChange: true,
	})
	require.NoError(t, err)
	type started struct {
		run     RunContext
		session string
	}
	type delivery struct {
		dest    channel.Destination
		message string
	}
	begun := make(chan started, 1)
	sent := make(chan delivery, 1)
	release := make(chan struct{})
	runner := NewRunner(mgr, logger.NewDefault(), func(ctx context.Context, session, _ string) (string, error) {
		begun <- started{RunContextFrom(ctx), session}
		select {
		case <-release:
			return "test result", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}, func(_ context.Context, _ *sql.Tx, _ string, _ string) error { return nil },
		testRegistry(t, testAdapter{"telegram", func(_ context.Context, target channel.Destination, message string) error {
			sent <- delivery{target, message}
			return nil
		}}))
	_, err = runner.RunNow(ctx, "chat-debug", *job)
	require.ErrorContains(t, err, "stopped")
	runner.Start()
	defer runner.Stop()
	id, err := runner.RunNow(ctx, "chat-debug", *job)
	require.NoError(t, err)
	running, err := runner.ManualRunResult(ctx, "chat-debug", id, 0)
	require.NoError(t, err)
	require.Equal(t, "running", running.Status)
	_, err = runner.ManualRunResult(ctx, "chat-other", id, 0)
	require.ErrorContains(t, err, "not found")
	select {
	case run := <-begun:
		require.Equal(t, job.ID, run.run.JobID)
		require.Equal(t, Toolsets{"web"}, run.run.EnabledToolsets)
		require.Equal(t, job.SessionID, run.session)
	case <-time.After(2 * time.Second):
		t.Fatal("manual execution waited for the scheduler tick")
	}
	_, err = runner.RunNow(ctx, "chat-debug", *job)
	require.ErrorContains(t, err, "already running")
	close(release)
	select {
	case result := <-sent:
		require.Equal(t, dest, result.dest)
		require.Contains(t, result.message, "Manual schedule run")
		require.Contains(t, result.message, "test result")
	case <-time.After(2 * time.Second):
		t.Fatal("manual result was not delivered")
	}
	jobs, err := mgr.Find(ctx, job.SessionID, job.ID, "")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, job.Status, jobs[0].Status)
	require.True(t, job.NextRunAt.Equal(*jobs[0].NextRunAt))
	require.Nil(t, jobs[0].LastRunAt)
	result, err := NewRunner(mgr, logger.NewDefault(), nil, nil, nil).ManualRunResult(ctx, "chat-debug", id, 0)
	require.NoError(t, err)
	require.Equal(t, "completed", result.Status)
	require.Equal(t, "test result", result.Output)
}
