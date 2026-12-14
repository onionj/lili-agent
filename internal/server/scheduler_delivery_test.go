package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestSchedulerDeliversDirectCommandsAndRemindersWithoutModel(t *testing.T) {
	ctx := t.Context()
	var requests atomic.Int64
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer model.Close()
	data := t.TempDir()
	env := &envs.Env{
		InitialAdminUser: "fixture", InitialAdminPass: "fixture-password", JWTSecret: strings.Repeat("x", 32),
		RouterBaseURL: model.URL, RouterAPIKey: "fixture", RouterModel: "fixture",
		DataDir: data, WorkspaceDir: filepath.Join(data, "workspace"), AgentDefaultLanguage: "en",
	}
	db, err := database.New(ctx, filepath.Join(data, "scheduler.db"))
	require.NoError(t, err)
	defer db.Close(ctx)
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	s, err := New(env, db, cache, log, true)
	require.NoError(t, err)

	cases := []struct {
		name, prompt, output string
		mode                 scheduler.Mode
		fails                bool
	}{
		{"plain-reminder", "bash: This is reminder text.", "bash: This is reminder text.", scheduler.ModeReminder, false},
		{"shell-command", "bash: printf 'SHELL-873'", "SHELL-873", scheduler.ModeTask, false},
		{"python-command", "python: print('PYTHON-825')", "PYTHON-825", scheduler.ModeTask, false},
		{"silent-command", "bash: true", "Command completed.", scheduler.ModeTask, false},
		{"failing-command", "bash: printf 'Partial output'; printf 'fixture failure' >&2; exit 7", "Partial output", scheduler.ModeTask, true},
	}
	runAt := time.Now().Add(-time.Minute)
	for _, c := range cases {
		_, err := s.schedulerMgr.Create(ctx, scheduler.Job{SessionID: "chat-" + c.name, Name: c.name, TaskPrompt: c.prompt, Mode: c.mode, RunAt: &runAt})
		require.NoError(t, err)
	}

	s.schedulerRunner.Start()
	defer s.schedulerRunner.Stop()
	store := s.agent.GetSessionStore()
	manual, err := s.schedulerMgr.Create(ctx, scheduler.Job{SessionID: "chat-manual", Name: "manual-debug", Mode: scheduler.ModeReminder, TaskPrompt: "Immediate check", CronExpr: "@daily"})
	require.NoError(t, err)
	registry := s.agent.GetToolsRegistry()
	args := json.RawMessage(`{"action":"run_now","name":"manual-debug"}`)
	_, err = registry.Execute(scheduler.WithSession(ctx, "chat-other"), "schedule_task", args)
	require.ErrorContains(t, err, "no matching schedule")
	manualCtx := scheduler.WithSession(ctx, "chat-manual")
	_, err = registry.Execute(scheduler.WithRunContext(manualCtx, scheduler.RunContext{JobID: "job"}), "schedule_task", args)
	require.ErrorContains(t, err, "interactive chat")
	requester := scheduler.WithSession(tools.WithSharedSessions(ctx), "chat-other")
	out, err := registry.Execute(requester, "schedule_task", args)
	require.NoError(t, err)
	runID := out.(map[string]string)["run_id"]
	require.NotEmpty(t, runID)
	require.Eventually(t, func() bool {
		history, err := store.GetHistory(ctx, "chat-manual", 5)
		return err == nil && len(history) == 1 && strings.Contains(history[0].Content, "Manual schedule run\n\nImmediate check")
	}, 2*time.Second, 20*time.Millisecond)
	readArgs, err := json.Marshal(map[string]string{"action": "get_run", "run_id": runID})
	require.NoError(t, err)
	read, err := registry.Execute(requester, "schedule_task", readArgs)
	require.NoError(t, err)
	require.Equal(t, "Immediate check", read.(scheduler.ManualRunResult).Output)
	_, err = registry.Execute(manualCtx, "schedule_task", readArgs)
	require.ErrorContains(t, err, "not found")
	jobs, err := s.schedulerMgr.Find(ctx, "chat-manual", manual.ID, "")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.True(t, manual.NextRunAt.Equal(*jobs[0].NextRunAt))
	require.Eventually(t, func() bool {
		jobs, err := s.schedulerMgr.ListAll(ctx)
		if err != nil || len(jobs) != len(cases)+1 {
			return false
		}
		for _, job := range jobs {
			if job.ID != manual.ID && job.Status != "completed" {
				return false
			}
		}
		return true
	}, 25*time.Second, 100*time.Millisecond)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			history, err := store.GetHistory(ctx, "chat-"+c.name, 5)
			require.NoError(t, err)
			require.Len(t, history, 1)
			require.Equal(t, llm.RoleAssistant, history[0].Role)
			expectedFooter := "\n\n⏰ " + c.name
			if c.fails {
				require.True(t, strings.HasPrefix(history[0].Content, c.output+"\n\n"))
				require.Contains(t, history[0].Content, "fixture failure")
				require.True(t, strings.HasSuffix(history[0].Content, expectedFooter))
			} else {
				require.Equal(t, c.output+expectedFooter, history[0].Content)
			}
		})
	}
	require.Zero(t, requests.Load())
}
