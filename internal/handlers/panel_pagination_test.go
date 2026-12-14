package handlers_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestPanelSearchAndPagination(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	workspace := t.TempDir()
	ag.GetToolsRegistry().Register(tools.NewFileOpsTool(workspace))
	handlers.NewWebHandler(ag, nil, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)

	for i := 1; i <= 55; i++ {
		require.NoError(t, ag.GetMemoryManager().Save(t.Context(), fmt.Sprintf("orchard fact %02d", i)))
		slug := fmt.Sprintf("fixture-skill-%02d", i)
		dir := filepath.Join(workspace, "skills", slug)
		require.NoError(t, os.MkdirAll(dir, 0700))
		description := "orchard guide"
		if i == 55 {
			description += " honeysuckle"
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+slug+"\ndescription: "+description+"\n---\nPrivate body\n"), 0600))
		require.NoError(t, ag.GetSessionStore().SetSessionTitle(t.Context(), fmt.Sprintf("fixture-chat-%02d", i), fmt.Sprintf("Orchard chat %02d", i)))
	}

	get := func(path, target string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if target != "" {
			req.Header.Set("HX-Request", "true")
			req.Header.Set("HX-Target", target)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}

	firstMemoryPage := get("/memories?q=orchard", "")
	require.Contains(t, firstMemoryPage, "Results (55)")
	require.Contains(t, firstMemoryPage, "page=3&amp;q=orchard")
	require.Contains(t, firstMemoryPage, "Last page")
	require.Contains(t, firstMemoryPage, "orchard fact 55")
	require.NotContains(t, firstMemoryPage, "orchard fact 01")
	memoryTail := get("/memories?q=orchard&page=3", "memory-results")
	require.Contains(t, memoryTail, "orchard fact 01")
	require.NotContains(t, memoryTail, "orchard fact 55")
	require.Contains(t, memoryTail, "page=2&amp;q=orchard")
	require.NotContains(t, memoryTail, "Last page")
	require.NotContains(t, memoryTail, "<html")
	require.Contains(t, get("/memories?q=xylophone&page=9", "memory-results"), "Results (0)")

	firstSkillPage := get("/skills", "")
	require.Contains(t, firstSkillPage, "Skills (55)")
	require.Contains(t, firstSkillPage, "/skills?page=3")
	require.Contains(t, firstSkillPage, "Last page")
	require.Contains(t, firstSkillPage, "fixture-skill-01")
	require.NotContains(t, firstSkillPage, "fixture-skill-55")
	skillTail := get("/skills?q=orchard&page=3", "skill-results")
	require.Contains(t, skillTail, "Results (55)")
	require.Contains(t, skillTail, "fixture-skill-55")
	require.NotContains(t, skillTail, "Private body")
	require.NotContains(t, skillTail, "<html")
	require.Contains(t, get("/skills?q=honeysuckle&page=9", "skill-results"), "fixture-skill-55")

	fullPrompt := get("/prompt?session_id=fixture-chat-01", "")
	require.Contains(t, fullPrompt, "Orchard chat 01")
	require.NotContains(t, fullPrompt, "Orchard chat 02")
	picker := get("/prompt/sessions?q=fixture-chat-02&session_id=fixture-chat-01", "prompt-session-results")
	require.Contains(t, picker, "Orchard chat 02")
	require.NotContains(t, picker, "Orchard chat 01")
}

func TestScheduleAndTokenPanelPages(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	db, err := database.New(t.Context(), filepath.Join(t.TempDir(), "panel.db"))
	require.NoError(t, err)
	defer db.SQL.Close()
	_, err = database.NewMigrationManager(db.SQL, logger.NewDefault()).RunMigrations(t.Context(), &envs.Env{})
	require.NoError(t, err)
	schedules := scheduler.NewManager(db.SQL)
	tracker := agent.NewTokenTracker(db.SQL)
	ag.SetTokenTracker(tracker)
	handlers.NewWebHandler(ag, schedules, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)

	for i := 1; i <= 25; i++ {
		label := fmt.Sprintf("orchard-schedule-%02d", i)
		_, err := schedules.CreateReminder(t.Context(), "web-default", label, time.Now().Add(time.Hour))
		require.NoError(t, err)
		require.NoError(t, tracker.RecordLog(t.Context(), "web-default", "fixture", fmt.Sprintf("orchard-query-%02d", i), llm.Usage{PromptTokens: 10, TotalTokens: 10}, 1, 0))
	}

	get := func(path, target string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if target != "" {
			req.Header.Set("HX-Target", target)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	require.Equal(t, 24, strings.Count(get("/schedules", ""), `class="schedule-row"`))
	second := get("/schedules?page=2", "schedule-list")
	require.Contains(t, second, "orchard-schedule-01")
	require.NotContains(t, second, "<html")
	require.Equal(t, 1, strings.Count(second, `class="schedule-row"`))
	firstLogs := get("/tokens", "")
	require.Contains(t, firstLogs, "orchard-query-25")
	require.NotContains(t, firstLogs, "orchard-query-01")
	secondLogs := get("/tokens?page=2", "")
	require.Contains(t, secondLogs, "orchard-query-01")
	require.NotContains(t, secondLogs, "orchard-query-25")
	require.Contains(t, secondLogs, ">250</div>")
}

func TestDailyScheduleInBrowserZoneAndNotificationPolicy(t *testing.T) {
	ag, router, cleanup := setupTestAgent(t)
	defer cleanup()
	ctx := t.Context()
	db, err := database.New(ctx, filepath.Join(t.TempDir(), "daily.db"))
	require.NoError(t, err)
	defer db.SQL.Close()
	_, err = database.NewMigrationManager(db.SQL, logger.NewDefault()).RunMigrations(ctx, &envs.Env{})
	require.NoError(t, err)
	manager := scheduler.NewManager(db.SQL)
	handlers.NewWebHandler(ag, manager, nil, nil, nil, logger.NewDefault()).RegisterRoutes(router)
	post := func(path string, data url.Values, code int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(data.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, code, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	data := url.Values{"type": {"daily"}, "task_prompt": {"Read status"}, "daily_time": {"09:15"}, "timezone": {"Asia/Tehran"}, "notify_on_change": {"true"}, "session_id": {"chat-sample"}}
	post("/schedules/add", data, 200)
	jobs, err := manager.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	job := jobs[0]
	require.True(t, job.NotifyOnChange)
	require.Equal(t, "05:45", job.NextRunAt.UTC().Format("15:04"))
	require.Equal(t, "chat-sample", job.SessionID)
	path := "/schedules/" + job.ID + "/notifications"
	post(path, url.Values{}, 400)
	post(path, url.Values{"notify_on_change": {"false"}}, 200)
	jobs, err = manager.ListAll(ctx)
	require.NoError(t, err)
	require.False(t, jobs[0].NotifyOnChange)
	for _, z := range []string{"", "Unknown/City", "UTC 2 3 * * *"} {
		data.Set("timezone", z)
		post("/schedules/add", data, 400)
	}
	data.Set("timezone", "Asia/Tehran")
	data.Set("daily_time", "25:30")
	post("/schedules/add", data, 400)
}
