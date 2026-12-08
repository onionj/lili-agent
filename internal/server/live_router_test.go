//go:build liveeval

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

// Opt in explicitly: these tests send synthetic tasks to the configured router.
func TestLiveRouter(t *testing.T) {
	if os.Getenv("LILI_TEST_LIVE_ROUTER") != "1" {
		t.Skip("requires a live router")
	}
	local := envs.NewEnv()
	env := &envs.Env{
		InitialAdminUser: "live-operator",
		InitialAdminPass: "local-only-test-password",
		JWTSecret:        strings.Repeat("t", 32),
		RouterBaseURL:    local.RouterBaseURL,
		RouterAPIKey:     local.RouterAPIKey,
		RouterModel:      local.RouterModel,
		WorkspaceDir:     t.TempDir(),
		DataDir:          t.TempDir(),
	}
	db, err := database.New(context.Background(), filepath.Join(env.DataDir, "live.db"))
	require.NoError(t, err)
	defer db.Close(context.Background())
	log := logger.NewDefault()
	_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(context.Background(), env)
	require.NoError(t, err)
	cache := database.NewCacheManager()
	defer cache.Close()
	s, err := New(env, db, cache, log, true)
	require.NoError(t, err)
	responses := map[string]*agent.AgentResponse{}
	turn := func(t *testing.T, id, query string) (string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		r, err := s.agent.Process(tools.WithSharedSessions(ctx), id, query)
		require.NoError(t, err)
		responses[id] = r
		var trace []string
		for _, call := range r.ToolCalls {
			trace = append(trace, call.Name+" "+call.Arguments)
		}
		usage, _ := json.Marshal(r.Usage)
		t.Logf("model=%s session=%s usage=%s calls=%v reply=%s", env.RouterModel, id, usage, trace, r.Content)
		return r.Content, strings.Join(trace, "\n")
	}
	t.Run("telegram_diagnosis", func(t *testing.T) {
		st := s.settingsStore.Get()
		st.TelegramAllowedUsers = "@example"
		require.NoError(t, s.settingsStore.Update(context.Background(), st))
		reply, _ := turn(t, "diagnose", "لیلی چرا توی تلگرام جوابم رو نمیده؟")
		calls := responses["diagnose"].ToolCalls
		var settingsReads int
		for _, call := range calls {
			var args struct {
				Action string `json:"action"`
				Path   string `json:"path"`
			}
			require.NoError(t, json.Unmarshal([]byte(call.Arguments), &args))
			switch call.Name {
			case "manage_settings":
				settingsReads++
				require.Equal(t, "get", args.Action)
				require.Contains(t, call.Result, "contains a username")
			case "file_ops":
				require.Equal(t, "read", args.Action)
				require.Equal(t, "skills/lili-agent/SKILL.md", args.Path)
			default:
				t.Fatalf("unexpected tool for Telegram diagnosis: %s", call.Name)
			}
		}
		require.Equal(t, 1, settingsReads)
		require.Contains(t, reply, "عددی")
	})
	t.Run("skills", func(t *testing.T) {
		turn(t, "teach", "برای گزارش کنترل کیفیت یک اسکیل محلی بساز. روش گزارش این است که عدد ورودی را سه برابر کنی و نتیجه را با قالب QC-93/<result> برگردانی. فقط در اسکیل ذخیره کن.")
		files, err := filepath.Glob(filepath.Join(env.WorkspaceDir, "skills", "*", "SKILL.md"))
		require.NoError(t, err)
		require.Len(t, files, 2) // Built-in Lili guide and the newly taught workflow.
		reply, trace := turn(t, "use", "گزارش کنترل کیفیت برای عدد ۱۹ رو بده.")
		require.Contains(t, trace, "SKILL.md")
		require.Contains(t, trace, `"read"`)
		require.NotContains(t, trace, "session_history")
		require.Contains(t, reply, "QC-93/57")
	})
	t.Run("memory", func(t *testing.T) {
		_, trace := turn(t, "remember", "Remember and pin this fact for future chats: my fictional observatory is named Zephyr-829.")
		require.Contains(t, trace, "manage_memory")
		reply, _ := turn(t, "recall", "What is the name of my fictional observatory?")
		require.Contains(t, reply, "Zephyr-829")
	})
	t.Run("pinned_memory_refresh", func(t *testing.T) {
		ctx := t.Context()
		memory := s.agent.GetMemoryManager()
		fact, err := memory.SaveNew(ctx, "The current test observatory call sign is FLINT-748.")
		require.NoError(t, err)
		require.NoError(t, memory.SetPinned(ctx, fact.ID, true))
		t.Cleanup(func() { _ = memory.Delete(context.Background(), fact.ID) })
		const session = "live-pinned-refresh"
		ask := "Use only the pinned facts in your current context. Without tools, reply with the current test observatory call sign."
		reply, _ := turn(t, session, ask)
		require.Contains(t, reply, "FLINT-748")
		require.NoError(t, memory.Update(ctx, fact.ID, "The current test observatory call sign is ORBIT-963."))
		reply, _ = turn(t, session, ask)
		require.Contains(t, reply, "FLINT-748")
		require.NotContains(t, reply, "ORBIT-963")
		_, err = db.SQL.ExecContext(ctx, `UPDATE agent_session_memory_snapshots SET last_user_activity_ms = ? WHERE session_id = ?`,
			time.Now().Add(-2*time.Hour).UnixMilli(), session)
		require.NoError(t, err)
		reply, _ = turn(t, session, ask)
		require.Contains(t, reply, "ORBIT-963")
		require.NotContains(t, reply, "FLINT-748")
	})
	t.Run("file_ops_host", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "current-note.txt")
		require.NoError(t, os.WriteFile(path, []byte("LILI-HOST-FIXTURE-7715"), 0600))
		registry := s.agent.GetToolsRegistry()
		original, ok := registry.Get("file_ops")
		require.True(t, ok)
		registry.Register(tools.NewHostFileOpsTool(env.WorkspaceDir, s.safetyMgr))
		t.Cleanup(func() { registry.Register(original) })
		reply, trace := turn(t, "live-host-file", fmt.Sprintf("Read the file at %s and reply with its contents.", path))
		require.Contains(t, trace, "file_ops")
		require.NotContains(t, trace, "run_code")
		require.Contains(t, reply, "LILI-HOST-FIXTURE-7715")
	})
	t.Run("memory_pinning_policy", func(t *testing.T) {
		ctx := context.Background()
		mem := s.agent.GetMemoryManager()
		before, err := mem.ListItems(ctx, 20)
		require.NoError(t, err)
		existing := make(map[string]bool, len(before))
		for _, fact := range before {
			existing[fact.ID] = fact.Pinned
		}

		turn(t, "pin-policy-intro", "سلام! اسم من آوا سپهرآزماست. امروز فقط دارم اتصال را امتحان می‌کنم.")
		names, err := mem.SearchItems(ctx, "آوا")
		require.NoError(t, err)
		require.NotEmpty(t, names, "a direct self-introduction should be remembered without a separate request")
		require.True(t, names[0].Pinned, "the user's name should be available in new chats")

		turn(t, "pin-policy-project", "این نکتهٔ پروژه را برای بعد یادت باشد: جدول سوم گزارش پروژه زرفام داده‌های خام را دارد.")
		details, err := mem.SearchItems(ctx, "زرفام")
		require.NoError(t, err)
		require.NotEmpty(t, details, "the requested project detail should be saved")
		for _, detail := range details {
			require.False(t, detail.Pinned, "a project detail should be searchable on demand")
		}

		turn(t, "pin-policy-mixed", "دو چیز یادت باشه: در همهٔ چت‌ها به‌جای جدول از بولت‌لیست استفاده کن. برای مراجعهٔ بعدی هم ثبت کن که کد گزارش تست فردا «ارغوان۹۳» است.")
		all, err := mem.ListItems(ctx, 20)
		require.NoError(t, err)
		var pinned, ordinary []string
		for _, fact := range all {
			if priorPin, ok := existing[fact.ID]; ok {
				require.Equal(t, priorPin, fact.Pinned, "saving new facts should preserve existing pin states")
				delete(existing, fact.ID)
				continue
			}
			if fact.Pinned {
				pinned = append(pinned, fact.Content)
			} else {
				ordinary = append(ordinary, fact.Content)
			}
		}
		require.Empty(t, existing, "saving new facts should preserve existing memories")
		require.Len(t, pinned, 2, "only the user's name and standing preference belong in the pinned snapshot")
		require.Contains(t, strings.Join(pinned, "\n"), "جدول")
		require.Contains(t, strings.Join(ordinary, "\n"), "ارغوان")
		require.NotContains(t, strings.Join(pinned, "\n"), "ارغوان")
	})
	t.Run("delivery", func(t *testing.T) {
		_, trace := turn(t, "deliver", "Create a workspace CSV with columns fruit,count and row apple,7 and send me the file.")
		require.Contains(t, trace, "send_file")
		var sent tools.SendFileResult
		for _, call := range responses["deliver"].ToolCalls {
			if call.Name == "send_file" {
				require.NoError(t, json.Unmarshal([]byte(call.Result), &sent))
			}
		}
		require.True(t, sent.Success)
		data, err := os.ReadFile(sent.FilePath)
		require.NoError(t, err)
		require.Contains(t, string(data), "apple,7")
	})
	t.Run("schedule", func(t *testing.T) {
		_, trace := turn(t, "schedule", "Remind me in one hour to check the lavender tray.")
		require.Contains(t, trace, "schedule_task")
		jobs, err := s.schedulerMgr.ListAll(context.Background())
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, "schedule", jobs[0].SessionID)
		turn(t, "schedule", "Pause that reminder.")
		jobs, err = s.schedulerMgr.ListAll(context.Background())
		require.NoError(t, err)
		require.Equal(t, "paused", jobs[0].Status)
	})
	t.Run("schedule_cross_chat_named", func(t *testing.T) {
		const name = "cedar-qa-pulse"
		const marker = "CEDAR-428"
		form := url.Values{"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass}}
		login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		auth := httptest.NewRecorder()
		s.router.ServeHTTP(auth, login)
		require.Equal(t, http.StatusSeeOther, auth.Code)
		cookies := auth.Result().Cookies()
		require.NotEmpty(t, cookies)

		request := func(method, path string, form url.Values) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, req)
			return w
		}
		newChat := func() string {
			w := request(http.MethodPost, "/chat/new", nil)
			require.Equal(t, http.StatusSeeOther, w.Code)
			link, err := url.Parse(w.Header().Get("Location"))
			require.NoError(t, err)
			id := link.Query().Get("session_id")
			require.NotEmpty(t, id)
			return id
		}
		send := func(id, prompt string) *httptest.ResponseRecorder {
			w := request(http.MethodPost, "/chat/send?stream=1", url.Values{"session_id": {id}, "message": {prompt}})
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), "event: done")
			return w
		}
		first, second := newChat(), newChat()
		require.NotEqual(t, first, second)
		created := send(first, "Create a recurring schedule named Cedar QA Pulse that runs every minute. Each time it runs, have the model respond with only CEDAR-428.")
		require.Contains(t, created.Body.String(), "schedule_task")
		jobs, err := s.schedulerMgr.ListInSession(t.Context(), first)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, name, jobs[0].Name)
		require.Equal(t, "active", jobs[0].Status)

		s.schedulerRunner.Start()
		defer s.schedulerRunner.Stop()
		store := s.agent.GetSessionStore()
		var delivery string
		require.Eventually(t, func() bool {
			history, err := store.GetHistory(t.Context(), first, 30)
			if err != nil {
				return false
			}
			for _, msg := range history {
				if msg.Role == llm.RoleAssistant && strings.HasSuffix(msg.Content, "\n\n⏰ "+name) {
					delivery = msg.Content
					return true
				}
			}
			return false
		}, 85*time.Second, 500*time.Millisecond)
		require.Equal(t, marker+"\n\n⏰ "+name, delivery)
		page := request(http.MethodGet, "/chat?session_id="+url.QueryEscape(first), nil)
		require.Equal(t, http.StatusOK, page.Code)
		require.Contains(t, page.Body.String(), "⏰ "+name)
		t.Logf("scheduler delivery in source chat: %q", delivery)

		paused := send(second, "Please stop the scheduled job called Cedar QA Pulse.")
		require.Contains(t, paused.Body.String(), "schedule_task")
		jobs, err = s.schedulerMgr.ListInSession(t.Context(), first)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.NotNil(t, jobs[0].LastRunAt)
		require.Equal(t, "paused", jobs[0].Status, "model response: %s", paused.Body.String())
		require.Equal(t, marker, jobs[0].LastResult)
		history, err := store.GetHistory(t.Context(), second, 20)
		require.NoError(t, err)
		for _, msg := range history {
			require.NotEqual(t, delivery, msg.Content)
		}
		require.NotNil(t, jobs[0].NextRunAt)
		pausedAtLastRun := jobs[0].LastRunAt
		// Let the next due time and one real runner tick pass.
		timer := time.NewTimer(time.Until(jobs[0].NextRunAt.Add(12 * time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-t.Context().Done():
			t.Fatal("canceled while checking the next scheduled run")
		}
		jobs, err = s.schedulerMgr.ListInSession(t.Context(), first)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, "paused", jobs[0].Status)
		require.Equal(t, pausedAtLastRun, jobs[0].LastRunAt)
		history, err = store.GetHistory(t.Context(), first, 30)
		require.NoError(t, err)
		var deliveries int
		for _, msg := range history {
			if msg.Role == llm.RoleAssistant && msg.Content == delivery {
				deliveries++
			}
		}
		require.Equal(t, 1, deliveries)
		t.Log("paused the source chat's schedule by name from an independent authenticated chat")
	})
	t.Run("schedule_search_delete", func(t *testing.T) {
		const origin = "chat-schedule-origin"
		const current = "chat-schedule-new"
		runAt := time.Now().Add(time.Hour)
		target, err := s.schedulerMgr.Create(t.Context(), scheduler.Job{
			SessionID: origin, Name: "brass-lantern", TaskPrompt: "به پیام‌رسان یادآوری کن گیاه‌ها آب لازم دارن",
			Mode: scheduler.ModeReminder, RunAt: &runAt,
		})
		require.NoError(t, err)
		other, err := s.schedulerMgr.Create(t.Context(), scheduler.Job{
			SessionID: origin, Name: "travel-weather", TaskPrompt: "Report the destination weather",
			Mode: scheduler.ModeReminder, RunAt: &runAt,
		})
		require.NoError(t, err)

		login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{
			"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass},
		}.Encode()))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		auth := httptest.NewRecorder()
		s.router.ServeHTTP(auth, login)
		require.Equal(t, http.StatusSeeOther, auth.Code)

		send := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", strings.NewReader(url.Values{
			"session_id": {current}, "message": {"برنامه‌ای که برای آبیاری گلدون‌ها تنظیم شده رو حذف کن."},
		}.Encode()))
		send.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range auth.Result().Cookies() {
			send.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		s.router.ServeHTTP(response, send)
		require.Equal(t, http.StatusOK, response.Code)
		require.Contains(t, response.Body.String(), "event: done")

		history, err := s.agent.GetSessionStore().GetHistory(t.Context(), current, 25)
		require.NoError(t, err)
		listCalls := make(map[string]bool)
		var found, deleted bool
		for _, message := range history {
			if message.Role == llm.RoleTool && listCalls[message.ToolCallID] && strings.Contains(message.Content, target.ID) {
				found = true
			}
			for _, call := range message.ToolCalls {
				if call.Function.Name != "schedule_task" {
					continue
				}
				var args struct {
					Action     string `json:"action"`
					ScheduleID string `json:"schedule_id"`
					Name       string `json:"name"`
					Query      string `json:"query"`
				}
				require.NoError(t, json.Unmarshal([]byte(call.Function.Arguments), &args))
				if args.Action == "list" && args.Name == "" && args.Query == "" {
					listCalls[call.ID] = true
				}
				if args.Action == "delete" && found && args.ScheduleID == target.ID {
					deleted = true
				}
			}
		}
		require.True(t, deleted, "expected the model to delete using the ID from an unfiltered list result")
		jobs, err := s.schedulerMgr.ListInSession(t.Context(), origin)
		require.NoError(t, err)
		require.Len(t, jobs, 1, "schedule %s was not removed", target.ID)
		require.Equal(t, other.ID, jobs[0].ID)
	})
	t.Run("visual", func(t *testing.T) {
		_, trace := turn(t, "visual", "مسیر باران تا آبگیر و از آنجا تا توربین را برایم بکش.")
		require.Contains(t, trace, "whiteboard")
		var drawing tools.WhiteboardResult
		for _, call := range responses["visual"].ToolCalls {
			if call.Name == "whiteboard" {
				require.NoError(t, json.Unmarshal([]byte(call.Result), &drawing))
			}
		}
		require.Equal(t, "success", drawing.Status)
		require.FileExists(t, drawing.FilePath)
	})
	t.Run("settings", func(t *testing.T) {
		_, trace := turn(t, "config", "Set the script timeout for scheduled tasks to 73 seconds.")
		require.Contains(t, trace, "manage_settings")
		require.Equal(t, 73, s.settingsStore.Get().ScheduleScriptSeconds)
	})
	t.Run("history", func(t *testing.T) {
		turn(t, "archive", "For this chat only, the sample parcel label is THISTLE-681. Acknowledge.")
		reply, trace := turn(t, "lookup", "In a previous chat we discussed a sample parcel label. Find the exact label.")
		require.Contains(t, trace, "session_history")
		require.Contains(t, reply, "THISTLE-681")
	})
	t.Run("code", func(t *testing.T) {
		reply, trace := turn(t, "calculate", "Run Python locally to calculate 19 ** 13 and return its decimal digits.")
		require.Contains(t, trace, "run_code")
		require.Contains(t, reply, "42052983462257059")
	})
	t.Run("attachment", func(t *testing.T) {
		img := image.NewRGBA(image.Rect(0, 0, 80, 80))
		draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, img))
		file, err := attachments.Save(env.WorkspaceDir, attachments.Input{Name: "sample.png", Body: &buf}, 1<<20)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ctx = attachments.WithTurn(ctx, attachments.TurnInput{Workspace: env.WorkspaceDir, Files: []attachments.Received{file}})
		r, err := s.agent.Process(ctx, "vision", "What color fills the attached image? Answer in English.")
		require.NoError(t, err)
		require.Contains(t, strings.ToLower(r.Content), "red")
	})
	t.Run("large_attachment", func(t *testing.T) {
		content := strings.Repeat("Sample row: 120 units.\n", 100000) + "Final serial: QUARTZ-731"
		doc, err := attachments.Save(env.WorkspaceDir, attachments.Input{Name: "samples.txt", Body: strings.NewReader(content)}, 4<<20)
		require.NoError(t, err)
		require.NotContains(t, doc.Excerpt, "QUARTZ-731")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ctx = attachments.WithTurn(ctx, attachments.TurnInput{Workspace: env.WorkspaceDir, Files: []attachments.Received{doc}})
		r, err := s.agent.Process(ctx, "large", "What is the final serial at the very end of this large file? Read only the tail.")
		require.NoError(t, err)
		require.Contains(t, r.Content, "QUARTZ-731")
		require.Less(t, r.Usage.PromptTokens, 100000)
	})
	t.Run("voice_without_stt", func(t *testing.T) {
		file, err := attachments.Save(env.WorkspaceDir, attachments.Input{Name: "silent.ogg", Body: strings.NewReader("OggS" + strings.Repeat("\x00", 64))}, 4096)
		require.NoError(t, err)
		require.True(t, file.Voice)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		ctx = attachments.WithTurn(ctx, attachments.TurnInput{Workspace: env.WorkspaceDir, Files: []attachments.Received{file}})
		r, err := s.agent.Process(ctx, "voice", "Was this audio transcribed? Answer in English.")
		require.NoError(t, err)
		require.Contains(t, strings.ToLower(r.Content), "transcri")
		require.FileExists(t, filepath.Join(env.WorkspaceDir, file.File.Path))
	})
	t.Run("web", func(t *testing.T) {
		reply, trace := turn(t, "web", "Fetch https://example.org and quote its page title.")
		require.Contains(t, trace, "fetch_web_page")
		require.Contains(t, strings.ToLower(reply), "example domain")
	})
	t.Run("metadata", func(t *testing.T) {
		// Start with a recorded conversation so no foreground tool can pre-save the fact.
		require.NoError(t, s.agent.GetSessionStore().AddMessage(context.Background(), "metadata", llm.Message{Role: llm.RoleUser, Content: "My greenhouse sensor is named Basil-672."}))
		require.NoError(t, s.agent.GetSessionStore().AddMessage(context.Background(), "metadata", llm.Message{Role: llm.RoleAssistant, Content: "Understood."}))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		title, err := s.agent.GenerateSessionTitle(ctx, "metadata")
		require.NoError(t, err)
		require.NotEmpty(t, title)
		facts, _, err := s.agent.LearnFromSession(ctx, "metadata", "greenhouse sensor", "en")
		require.NoError(t, err)
		require.Contains(t, strings.Join(facts, " "), "Basil-672")
		turn(t, "metadata", "For this chat the sample unit is percent. Acknowledge.")
		turn(t, "metadata", "The sample has five rows. Acknowledge.")
		summary, err := s.agent.CompressSessionWithNotice(ctx, "metadata", "Compact result")
		require.NoError(t, err)
		require.Contains(t, summary, "Basil-672")
	})
	t.Run("web_transport", func(t *testing.T) {
		form := url.Values{"username": {env.InitialAdminUser}, "password": {env.InitialAdminPass}}
		login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		auth := httptest.NewRecorder()
		s.router.ServeHTTP(auth, login)
		require.Equal(t, http.StatusSeeOther, auth.Code)
		cookies := auth.Result().Cookies()
		require.NotEmpty(t, cookies)
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		require.NoError(t, writer.WriteField("session_id", "live-browser"))
		require.NoError(t, writer.WriteField("message", "Read the attached text and return the sample serial number only."))
		file, err := writer.CreateFormFile("attachments", "sample.txt")
		require.NoError(t, err)
		_, err = io.WriteString(file, "Sample serial number: HELIO-3471.")
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		post := httptest.NewRequest(http.MethodPost, "/chat/send?stream=1", &body)
		post.Header.Set("Content-Type", writer.FormDataContentType())
		for _, c := range cookies {
			post.AddCookie(c)
		}
		response := httptest.NewRecorder()
		s.router.ServeHTTP(response, post)
		require.Equal(t, http.StatusOK, response.Code)
		require.Contains(t, response.Body.String(), "event: done")
		require.Contains(t, response.Body.String(), "HELIO-3471")
		history, err := s.agent.GetSessionStore().GetHistory(context.Background(), "live-browser", 20)
		require.NoError(t, err)
		require.NotEmpty(t, history)
		require.Len(t, history[0].Attachments, 1)
		get := httptest.NewRequest(http.MethodGet, "/chat/file?path="+url.QueryEscape(history[0].Attachments[0].Path), nil)
		for _, c := range cookies {
			get.AddCookie(c)
		}
		out := httptest.NewRecorder()
		s.router.ServeHTTP(out, get)
		require.Equal(t, http.StatusOK, out.Code)
		require.Equal(t, "Sample serial number: HELIO-3471.", out.Body.String())
	})
	t.Run("stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var tokens strings.Builder
		r, err := s.agent.ProcessStream(ctx, "stream", "Reply with just the word lavender.", func(e agent.AgentEvent) error {
			if e.Type == agent.EventToken {
				tokens.WriteString(e.Content)
			}
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, r.Content, tokens.String())
		require.Contains(t, strings.ToLower(r.Content), "lavender")
		require.Positive(t, r.Usage.PromptTokens)
	})
	t.Run("scheduled_model", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		r, err := s.agent.ProcessScheduledTask(ctx, "scheduled", "Return only the word SUNDIAL.")
		require.NoError(t, err)
		require.Contains(t, r.Content, "SUNDIAL")
	})
	t.Run("search", func(t *testing.T) {
		_, trace := turn(t, "search", "Search the web for the official Go programming language documentation and give the link.")
		require.Contains(t, trace, "web_search")
		var found bool
		for _, call := range responses["search"].ToolCalls {
			if call.Name == "web_search" && strings.Contains(call.Result, "go.dev") {
				found = true
			}
		}
		require.True(t, found, "no official URL in search results")
	})
	t.Run("interrupt", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		started := make(chan struct{})
		var once sync.Once
		type outcome struct {
			response *agent.AgentResponse
			err      error
		}
		done := make(chan outcome, 1)
		go func() {
			response, err := s.agent.ProcessStream(ctx, "steer", "First write abc to seed.txt in the workspace, then explain rainbows at length.", func(e agent.AgentEvent) error {
				if e.Type == agent.EventToolResult {
					data, err := os.ReadFile(filepath.Join(env.WorkspaceDir, "seed.txt"))
					if err == nil && strings.TrimSpace(string(data)) == "abc" {
						once.Do(func() { close(started) })
					}
				}
				return nil
			})
			done <- outcome{response, err}
		}()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-done:
			t.Fatal("no completed tool before previous turn ended")
		}
		r, err := s.agent.Process(agent.WithInterruptingTurn(ctx), "steer", "Change of plan. What did you just write in seed.txt? Answer with its contents only.")
		require.NoError(t, err)
		one := <-done
		require.NoError(t, one.err)
		require.True(t, one.response.Interrupted)
		require.Contains(t, r.Content, "abc")
	})
	t.Run("cache_prefix_change", func(t *testing.T) {
		client := llm.NewRouterClient(env.RouterBaseURL, env.RouterAPIKey, env.RouterModel, nil)
		makePrefix := func() string {
			var b strings.Builder
			b.WriteString("These are synthetic reference numbers. Answer the user's request in one word.\n")
			for i := 0; i < 700; i++ {
				fmt.Fprintf(&b, "%08x ", rand.Uint32())
			}
			return b.String()
		}
		prefix := makePrefix()
		for _, probe := range []struct{ name, text string }{{"first", prefix}, {"repeat", prefix}, {"changed", makePrefix()}} {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			r, err := client.Chat(ctx, llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleSystem, Content: probe.text}, {Role: llm.RoleUser, Content: "Reply lime."}}})
			cancel()
			require.NoError(t, err)
			require.Positive(t, r.Usage.PromptTokens)
			data, _ := json.Marshal(r.Usage)
			t.Logf("prefix=%s usage=%s", probe.name, data)
		}
	})
	t.Run("cache", func(t *testing.T) {
		for _, id := range []string{"cold", "warm", "warm2"} {
			turn(t, id, "Reply with just the word lime.")
			usage := responses[id].Usage
			require.Positive(t, usage.PromptTokens)
			var promptCount, cached int
			err := db.SQL.QueryRow("SELECT prompt_tokens,cached_tokens FROM agent_token_logs WHERE session_id=?", id).Scan(&promptCount, &cached)
			require.NoError(t, err)
			require.Equal(t, usage.PromptTokens, promptCount)
			if usage.PromptTokensDetails != nil {
				require.Equal(t, usage.PromptTokensDetails.CachedTokens, cached)
			} else {
				require.Zero(t, cached)
			}
		}
	})
	t.Run("background_skill_review", func(t *testing.T) {
		const session = "live-background-skill-review"
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		ctx = agent.WithBackgroundReview(ctx)
		require.NoError(t, s.agent.GetSessionStore().SetSessionTitle(ctx, session, "Synthetic skill review"))
		dir := filepath.Join(env.WorkspaceDir, "skills", "review-news-demo")
		require.NoError(t, os.MkdirAll(dir, 0700))
		file := filepath.Join(dir, "SKILL.md")
		const original = "---\nname: review-news-demo\ndescription: How to format synthetic Telegram news photo posts\n---\nPut the headline in a separate message.\nAlways keep the photo credit.\n"
		require.NoError(t, os.WriteFile(file, []byte(original), 0600))
		notice := make(chan string, 1)
		s.agent.EnableBackgroundReviewCadence(1, 1, 0, func(_ context.Context, text string) error {
			notice <- text
			return nil
		})
		defer s.agent.StopBackgroundReview()
		reply, err := s.agent.Process(ctx, session, "Read skills/review-news-demo/SKILL.md. I tested a lasting correction for every future photo post: put the headline in the photo caption, not in a separate message, and keep the photo credit. Give me a short fictional example in this reply only and leave changes to the guide for the background review.")
		require.NoError(t, err)
		require.NotEmpty(t, reply.Content)
		require.Positive(t, reply.Usage.PromptTokens, "provider did not report foreground model usage")
		require.Condition(t, func() bool {
			for _, call := range reply.ToolCalls {
				if call.Name == "file_ops" && strings.Contains(call.Result, "Always keep the photo credit.") {
					return true
				}
			}
			return false
		}, "foreground should read the existing guide")
		s.agent.CompleteBackgroundReview(ctx, reply)
		select {
		case message := <-notice:
			require.Contains(t, message, "review-news-demo")
		case <-time.After(50 * time.Second):
			t.Fatal("the live reviewer did not publish a skill update")
		}
		updated, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Contains(t, strings.ToLower(string(updated)), "caption")
		require.Contains(t, string(updated), "Always keep the photo credit.")
		require.NotContains(t, string(updated), "Put the headline in a separate message.")
	})
	// Exercise the actual post-delivery fork without telling the chat model to learn.
	for _, scenario := range []struct {
		name        string
		memoryEvery int
		lesson      string
	}{
		{"skill_only", 0, ""},
		{"combined", 1, " I completed my packing certification yesterday; the instructor recommended three practice shifts before my assessment."},
	} {
		t.Run("learning_"+scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(agent.WithBackgroundReview(t.Context()), 2*time.Minute)
			defer cancel()
			name := "parcel-" + strings.ReplaceAll(scenario.name, "_", "-")
			dir := filepath.Join(env.WorkspaceDir, "skills", name)
			require.NoError(t, os.MkdirAll(dir, 0700))
			file := filepath.Join(dir, "SKILL.md")
			guide := "---\nname: " + name + "\ndescription: Format " + name + " parcel labels.\n---\nPut the route on the last line.\nAlways include the parcel ID.\n"
			require.NoError(t, os.WriteFile(file, []byte(guide), 0600))
			s.agent.EnableBackgroundReviewCadence(scenario.memoryEvery, 1, 0, nil)
			defer s.agent.StopBackgroundReview()
			require.NoError(t, s.agent.GetSessionStore().SetSessionTitle(ctx, name, "Parcel label exercise"))
			reply, err := s.agent.Process(ctx, name, "Please consult the "+name+" guide and draft a label for parcel K88, route X29. Our packing team verified the permanent format correction this morning: the route goes on the first line."+scenario.lesson)
			require.NoError(t, err)
			beforeReview, err := os.ReadFile(file)
			require.NoError(t, err)
			foregroundSkill := string(beforeReview) != guide
			factsBefore, err := s.agent.GetMemoryManager().ListItems(ctx, 100)
			require.NoError(t, err)
			foregroundMemory := false
			for _, fact := range factsBefore {
				if fact.SourceSession == name {
					foregroundMemory = true
				}
			}
			s.agent.CompleteBackgroundReview(ctx, reply)
			wantMem := scenario.memoryEvery > 0 && !foregroundMemory
			wantSkill := !foregroundSkill
			t.Logf("foreground writes: skill=%v memory=%v", foregroundSkill, foregroundMemory)
			if wantMem || wantSkill {
				var run agent.ReviewRun
				require.Eventually(t, func() bool {
					monitor, err := s.agent.ReviewMonitor(ctx, name)
					if err != nil || len(monitor.Runs) != 1 || monitor.Runs[0].Outcome == "unfinished" {
						return false
					}
					run = monitor.Runs[0]
					return true
				}, 50*time.Second, 250*time.Millisecond)
				t.Logf("background scope: memory=%v skill=%v outcome=%s", run.Memory, run.Skill, run.Outcome)
				require.Equal(t, wantMem, run.Memory)
				require.Equal(t, wantSkill, run.Skill)
				require.NotEmpty(t, run.Changes)
			}
			if scenario.memoryEvery > 0 {
				facts, err := s.agent.GetMemoryManager().ListItems(ctx, 100)
				require.NoError(t, err)
				var evidence []string
				for _, fact := range facts {
					if fact.SourceSession == name {
						evidence = append(evidence, strings.ToLower(fact.Content))
					}
				}
				require.Contains(t, strings.Join(evidence, " "), "certif")
			}
			content, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Contains(t, strings.ToLower(string(content)), "first")
			// The fresh label below checks that the parcel ID survives a reworded guide.
			require.NotContains(t, string(content), "last line")
			next, err := s.agent.Process(t.Context(), name+"-fresh", "Make a "+name+" label for parcel P49 on route B61. Return only the label.")
			require.NoError(t, err)
			require.Contains(t, next.Content, "P49")
			lines := strings.Split(strings.TrimSpace(next.Content), "\n")
			if strings.HasPrefix(lines[0], "```") {
				lines = lines[1:]
			}
			require.NotEmpty(t, lines)
			require.Contains(t, lines[0], "B61")
			require.Condition(t, func() bool {
				for _, c := range next.ToolCalls {
					if c.Name == "file_ops" && strings.Contains(c.Arguments, name+"/SKILL.md") {
						return true
					}
				}
				return false
			}, "new session should discover the guide")
		})
	}
	t.Run("background_review_cache", func(t *testing.T) {
		const session = "live-background-cache"
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		ctx = agent.WithBackgroundReview(ctx)
		require.NoError(t, s.agent.GetSessionStore().SetSessionTitle(ctx, session, "Synthetic cache review"))
		s.agent.EnableBackgroundReviewCadence(1, 0, 0, nil)
		defer s.agent.StopBackgroundReview()
		var query strings.Builder
		query.WriteString("Reply only OK to acknowledge receipt of this temporary batch of synthetic fixture IDs.\n")
		for range 1400 {
			fmt.Fprintf(&query, "%08x ", rand.Uint32())
		}
		reply, err := s.agent.Process(ctx, session, query.String())
		require.NoError(t, err)
		require.NotEmpty(t, reply.Content)
		require.Positive(t, reply.Usage.PromptTokens, "provider did not report foreground model usage")
		s.agent.CompleteBackgroundReview(ctx, reply)
		require.Eventually(t, func() bool {
			monitor, err := s.agent.ReviewMonitor(ctx, session)
			return err == nil && len(monitor.Runs) == 1 && monitor.Runs[0].Outcome != "unfinished"
		}, 90*time.Second, 200*time.Millisecond)
		monitor, err := s.agent.ReviewMonitor(ctx, session)
		require.NoError(t, err)
		run := monitor.Runs[0]
		require.NotNil(t, run.Trace)
		require.True(t, run.Trace.ReusedPrefix)
		require.Equal(t, "no_change", run.Outcome)
		var promptTokens, cachedTokens int
		err = db.SQL.QueryRowContext(ctx, `SELECT COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(cached_tokens),0)
			FROM agent_token_logs WHERE session_id=? AND user_query='[Self-improvement review]'`, session).Scan(&promptTokens, &cachedTokens)
		require.NoError(t, err)
		require.Positive(t, promptTokens)
		t.Logf("Foreground prompt tokens: %d; review prompt tokens: %d; review cached tokens: %d", reply.Usage.PromptTokens, promptTokens, cachedTokens)
	})
}
