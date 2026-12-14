package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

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

func TestScheduleToolPausesNamedScheduleAcrossInteractiveChats(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	ctx := t.Context()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	manager := scheduler.NewManager(db)
	tool := NewScheduleTool(manager)
	first := scheduler.WithSession(ctx, "chat-first")
	second := scheduler.WithSession(ctx, "chat-second")
	create := json.RawMessage(`{"action":"create_cron","name":"Cedar QA Pulse","task_prompt":"Return the fixture marker","cron_expression":"* * * * *"}`)
	_, err = tool.Execute(first, create)
	require.NoError(t, err)
	lookup := json.RawMessage(`{"action":"list","name":"Cedar QA Pulse"}`)
	pause := json.RawMessage(`{"action":"pause","name":"  cedar  qa pulse  "}`)
	reply, err := tool.Execute(second, lookup)
	require.NoError(t, err)
	require.NotContains(t, reply, "cedar-qa-pulse")
	_, err = tool.Execute(second, pause)
	require.ErrorContains(t, err, "no matching schedule")

	shared := WithSharedSessions(second)
	reply, err = tool.Execute(shared, lookup)
	require.NoError(t, err)
	require.Contains(t, reply, "cedar-qa-pulse")
	reply, err = tool.Execute(shared, pause)
	require.NoError(t, err)
	require.Contains(t, reply, "is paused")
	jobs, err := manager.ListInSession(ctx, "chat-first")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, "paused", jobs[0].Status)

	_, err = tool.Execute(second, create)
	require.ErrorContains(t, err, "schedule name \"cedar-qa-pulse\" is already in use")
	jobs, err = manager.ListInSession(ctx, "chat-second")
	require.NoError(t, err)
	require.Empty(t, jobs)
}

func TestScheduleToolSearchesAndDeletesAcrossInteractiveChats(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	ctx := t.Context()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	manager := scheduler.NewManager(db)
	tool := NewScheduleTool(manager)
	first := scheduler.WithSession(ctx, "chat-origin")
	second := scheduler.WithSession(ctx, "chat-current")
	_, err = tool.Execute(first, json.RawMessage(`{"action":"create_cron","name":"Travel checker","task_prompt":"هر روز بپرس مسافر الان کجایی","cron_expression":"0 9 * * *"}`))
	require.NoError(t, err)
	runAt := time.Now().Add(time.Hour)
	other, err := manager.Create(ctx, scheduler.Job{
		SessionID: "chat-origin", Name: "travel-checker-sandbox", Mode: scheduler.ModeReminder, RunAt: &runAt,
		TaskPrompt: "Weather details\n" + strings.Repeat("بررسی ", 40) + " Weather marker",
	})
	require.NoError(t, err)
	query := json.RawMessage(`{"action":"list","query":"مسافر کجایی"}`)
	list := json.RawMessage(`{"action":"list"}`)
	exactDelete := json.RawMessage(`{"action":"delete","name":"travel-checker"}`)
	result, err := tool.Execute(second, list)
	require.NoError(t, err)
	require.NotContains(t, result, "travel-checker")
	result, err = tool.Execute(second, query)
	require.NoError(t, err)
	require.NotContains(t, result, "travel-checker")
	_, err = tool.Execute(second, exactDelete)
	require.ErrorContains(t, err, "no matching schedule")

	shared := WithSharedSessions(second)
	result, err = tool.Execute(shared, list)
	require.NoError(t, err)
	require.Contains(t, result, other.Name)
	require.Contains(t, result, `"Weather details\n`)
	require.NotContains(t, result, "Weather marker")
	for _, lookup := range []json.RawMessage{query, json.RawMessage(`{"action":"list","name":"travel-checker"}`)} {
		result, err = tool.Execute(shared, lookup)
		require.NoError(t, err)
		require.Contains(t, result, "travel-checker")
		require.NotContains(t, result, other.Name)
	}
	result, err = tool.Execute(shared, json.RawMessage(`{"action":"list","query":"Weather marker"}`))
	require.NoError(t, err)
	require.Contains(t, result, other.Name)
	require.Contains(t, result, `"Weather details\n`)
	require.NotContains(t, result, "Weather marker")
	_, err = tool.Execute(shared, json.RawMessage(`{"action":"delete","name":"مسافر کجایی"}`))
	require.ErrorContains(t, err, "Use list with a query")
	jobs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	result, err = tool.Execute(shared, exactDelete)
	require.NoError(t, err)
	require.Contains(t, result, "was deleted")
	jobs, err = manager.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, other.ID, jobs[0].ID)
}

func TestScheduleToolPaginatesSearch(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	ctx := t.Context()
	for _, migration := range migrations.GetAll() {
		require.NoError(t, migration.Up(ctx, db, &envs.Env{}))
	}
	manager := scheduler.NewManager(db)
	runAt := time.Now().Add(time.Hour)
	for i := 1; i <= scheduleListPageSize+1; i++ {
		_, err := manager.Create(ctx, scheduler.Job{
			SessionID: "chat-origin", Name: fmt.Sprintf("greenhouse-%02d", i),
			TaskPrompt: "Check the greenhouse", Mode: scheduler.ModeReminder, RunAt: &runAt,
		})
		require.NoError(t, err)
	}
	tool := NewScheduleTool(manager)
	shared := WithSharedSessions(scheduler.WithSession(ctx, "chat-current"))
	first, err := tool.Execute(shared, json.RawMessage(`{"action":"list","query":"greenhouse"}`))
	require.NoError(t, err)
	require.Contains(t, first, fmt.Sprintf("offset %d", scheduleListPageSize))
	require.Equal(t, scheduleListPageSize, strings.Count(first.(string), "Schedule ID:"))
	args := fmt.Sprintf(`{"action":"list","query":"greenhouse","offset":%d}`, scheduleListPageSize)
	last, err := tool.Execute(shared, json.RawMessage(args))
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(last.(string), "Schedule ID:"))
	all := first.(string) + last.(string)
	for i := 1; i <= scheduleListPageSize+1; i++ {
		require.Equal(t, 1, strings.Count(all, fmt.Sprintf("greenhouse-%02d |", i)))
	}
}

func TestScheduleChangeNotificationsFromChat(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	ctx := scheduler.WithSession(t.Context(), "chat-watch")
	for _, m := range migrations.GetAll() {
		require.NoError(t, m.Up(ctx, db, &envs.Env{}))
	}
	mgr := scheduler.NewManager(db)
	tool := NewScheduleTool(mgr)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"create_cron","name":"stock","task_prompt":"Check stock","cron_expression":"@hourly","notify_on_change":true}`))
	require.NoError(t, err)
	result, err := tool.Execute(ctx, json.RawMessage(`{"action":"list"}`))
	require.NoError(t, err)
	require.Contains(t, result, "Notify on change: true")
	change := json.RawMessage(`{"action":"set_notifications","name":"stock","notify_on_change":false}`)
	_, err = tool.Execute(scheduler.WithSession(ctx, "other"), change)
	require.Error(t, err)
	_, err = tool.Execute(ctx, json.RawMessage(`{"action":"set_notifications","name":"stock"}`))
	require.Error(t, err)
	_, err = tool.Execute(ctx, change)
	require.NoError(t, err)
	jobs, err := mgr.ListAll(ctx)
	require.NoError(t, err)
	require.False(t, jobs[0].NotifyOnChange)
	for _, input := range []string{
		`{"action":"create_cron","task_prompt":"Hello","cron_mode":"reminder","cron_expression":"@daily","notify_on_change":true}`,
		`{"action":"create_task","task_prompt":"Hello","delay_minutes":5,"notify_on_change":true}`,
	} {
		_, err = tool.Execute(ctx, json.RawMessage(input))
		require.Error(t, err)
	}
}

func TestOnlyAuthorizedScheduleCreatorCanUseSourceBrowserProfile(t *testing.T) {
	ctx := scheduler.WithSession(t.Context(), "chat-sample")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	for _, m := range migrations.GetAll() {
		require.NoError(t, m.Up(ctx, db, &envs.Env{}))
	}
	manager := scheduler.NewManager(db)
	tool := NewScheduleTool(manager)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{{"admin-watch", WithBrowserAccess(ctx), true}, {"ordinary-watch", ctx, false}} {
		args, _ := json.Marshal(map[string]any{"action": "create_cron", "name": tc.name, "cron_expression": "@hourly", "task_prompt": "read agenda", "allow_browser_profile": true})
		_, err = tool.Execute(tc.ctx, args)
		require.NoError(t, err)
		jobs, err := manager.Find(ctx, "chat-sample", "", tc.name)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, tc.want, jobs[0].AllowBrowserProfile)
	}
}
