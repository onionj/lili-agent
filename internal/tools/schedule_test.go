package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/migrations"
	_ "modernc.org/sqlite"
)

func TestScheduleToolPreservesTelegramTopic(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := scheduler.WithSession(context.Background(), "tg:-100123456:topic:42")
	ctx = scheduler.WithTelegramDestination(ctx, -100123456, 42)
	for _, migration := range migrations.GetAll() {
		if err := migration.Up(ctx, db, &envs.Env{}); err != nil {
			t.Fatal(err)
		}
	}
	manager := scheduler.NewManager(db)
	tool := NewScheduleTool(manager)

	args := json.RawMessage(`{"action":"create_reminder","task_prompt":"Call Mina","delay_minutes":5}`)
	if _, err := tool.Execute(ctx, args); err != nil {
		t.Fatal(err)
	}
	jobs, err := manager.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %v, want one reminder", jobs)
	}
	job := jobs[0]
	if job.SessionID != "tg:-100123456:topic:42" || job.ChatID != -100123456 || job.ThreadID != 42 || job.Mode != scheduler.ModeReminder {
		t.Fatalf("wrong job destination or mode: %+v", job)
	}

	pause, err := json.Marshal(map[string]string{"action": "pause", "schedule_id": job.ID})
	if err != nil {
		t.Fatal(err)
	}
	otherTopic := scheduler.WithSession(ctx, "tg:-100123456:topic:43")
	if _, err := tool.Execute(otherTopic, pause); err == nil {
		t.Fatal("another topic could pause the schedule")
	}
	for range 2 {
		if _, err := tool.Execute(ctx, pause); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err = manager.ListAll(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Status != "paused" {
		t.Fatalf("expected the original schedule to stay paused: %v, %v", jobs, err)
	}
}
