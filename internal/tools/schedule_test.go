package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/migrations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestScheduleToolPreservesTelegramTopic(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := scheduler.WithSession(context.Background(), "tg:-100123456:topic:42")
	ctx = channel.WithDestination(ctx, channel.Destination{Channel: "telegram", Chat: "-100123456", Topic: "42"})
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
	if job.SessionID != "tg:-100123456:topic:42" || job.Destination.Chat != "-100123456" || job.Destination.Topic != "42" || job.Mode != scheduler.ModeReminder {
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
	remove, err := json.Marshal(map[string]string{"action": "delete", "schedule_id": job.ID})
	require.NoError(t, err)
	_, err = tool.Execute(ctx, remove)
	require.NoError(t, err)
	jobs, err = manager.ListAll(ctx)
	require.NoError(t, err)
	require.Empty(t, jobs)
}

func TestScheduleToolListsRemindersForCurrentConversation(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	tool := NewScheduleTool(scheduler.NewManager(db))
	shopping := scheduler.WithSession(ctx, "shopping")
	gardening := scheduler.WithSession(ctx, "gardening")
	_, err = tool.Execute(shopping, json.RawMessage(`{"action":"create_reminder","task_prompt":"Buy tea"}`))
	require.NoError(t, err)
	_, err = tool.Execute(gardening, json.RawMessage(`{"action":"create_reminder","task_prompt":"Water tomatoes"}`))
	require.NoError(t, err)
	list := json.RawMessage(`{"action":"list"}`)
	shoppingList, err := tool.Execute(shopping, list)
	require.NoError(t, err)
	assert.Contains(t, shoppingList, "Buy tea")
	assert.NotContains(t, shoppingList, "Water tomatoes")
	gardeningList, err := tool.Execute(gardening, list)
	require.NoError(t, err)
	assert.Contains(t, gardeningList, "Water tomatoes")
	assert.NotContains(t, gardeningList, "Buy tea")
}
