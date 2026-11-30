package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/backup"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/jwtutil"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/web"
	"github.com/onionj/lili-agent/web/templates"
)

// WebHandler serves the HTMX + templ dashboard and web interface
type WebHandler struct {
	liveTurns     sync.Map // session ID to active *chatLiveTurn
	agent         *agent.Agent
	schedulerMgr  *scheduler.Manager
	safetyMgr     *safety.Manager
	settingsStore *settings.Store
	env           *envs.Env
	logger        *logger.Logger
	authService   *services.AuthService
	captcha       *services.CaptchaService
	userManager   *database.UserManager
	roleManager   *database.RoleManager
	cache         *database.CacheManager
}

// NewWebHandler creates a new WebHandler
func NewWebHandler(ag *agent.Agent, sched *scheduler.Manager, sm *safety.Manager, st *settings.Store, env *envs.Env, log *logger.Logger) *WebHandler {
	return &WebHandler{
		agent:         ag,
		schedulerMgr:  sched,
		safetyMgr:     sm,
		settingsStore: st,
		env:           env,
		logger:        log,
	}
}

// SetAuth configures user authentication for the web dashboard
func (h *WebHandler) SetAuth(authService *services.AuthService, captcha *services.CaptchaService, userManager *database.UserManager, roleManager *database.RoleManager, cache *database.CacheManager) {
	h.authService = authService
	h.captcha = captcha
	h.userManager = userManager
	h.roleManager = roleManager
	h.cache = cache
}

// renderTempl renders a single templ.Component
func renderTempl(c *gin.Context, status int, component templ.Component) {
	renderMultiple(c, status, component)
}

// renderMultiple renders a sequence of templ components
func renderMultiple(c *gin.Context, status int, components ...templ.Component) {
	c.Status(status)
	c.Header("Content-Type", "text/html; charset=utf-8")
	for _, comp := range components {
		if err := comp.Render(c.Request.Context(), c.Writer); err != nil {
			c.String(http.StatusInternalServerError, "Failed to render: %v", err)
			return
		}
	}
}

// RegisterRoutes registers web UI routes and static asset serving
func (h *WebHandler) RegisterRoutes(r *gin.Engine) {
	// 1. Embedded Static File Server (/static/*)
	staticSubFS, err := fs.Sub(web.StaticFS, "static")
	if err == nil {
		r.StaticFS("/static", http.FS(staticSubFS))
	}

	// 2. Authentication Routes (public)
	r.GET("/login", h.LangMiddleware(), h.LoginPage)
	r.POST("/login", h.LangMiddleware(), h.LoginPost)
	r.GET("/logout", h.LogoutGet)

	// 3. Main Web Routes (protected by Auth and Router Config Check)
	mainGroup := r.Group("")
	mainGroup.Use(h.LangMiddleware())
	mainGroup.Use(h.WebAuthMiddleware())
	mainGroup.Use(h.EnsureRouterConfigured())
	{
		// Chat & Sessions (Root / serves ChatPage directly)
		mainGroup.GET("/", h.ChatPage)
		mainGroup.GET("/chat", h.ChatPage)
		mainGroup.POST("/chat/send", h.ChatSend)
		mainGroup.POST("/chat/safety/decision", h.ChatSafetyDecision)
		mainGroup.DELETE("/chat/clear", h.ChatClear)
		mainGroup.POST("/chat/new", h.ChatNewSession)
		mainGroup.POST("/chat/session/delete", h.ChatDeleteSession)
		mainGroup.POST("/chat/session/rename", h.ChatSessionRename)
		mainGroup.POST("/chat/session/rename-ai", h.ChatSessionRenameAI)
		mainGroup.POST("/chat/stop", h.ChatStop)
		mainGroup.GET("/chat/sync", h.ChatSync)
		mainGroup.GET("/chat/live", h.chatLive)
		mainGroup.GET("/chat/file", h.ChatDownloadFile)

		// Prompt & Soul
		mainGroup.GET("/prompt", h.PromptPage)
		mainGroup.PUT("/prompt/save", h.PromptSave)
		mainGroup.POST("/prompt/preview", h.PromptPreview)

		// Tools & Memories
		mainGroup.GET("/tools", h.ToolsPage)
		mainGroup.GET("/memories", h.MemoriesPage)
		mainGroup.POST("/memories/add", h.MemoryAdd)
		mainGroup.PUT("/memories/:id", h.MemoryUpdate)
		mainGroup.PUT("/memories/:id/pin", h.MemoryPin)
		mainGroup.DELETE("/memories/:id", h.MemoryDelete)
		mainGroup.DELETE("/memories/clear", h.MemoryClearAll)

		// Schedules & Calendar
		mainGroup.GET("/schedules", h.SchedulesPage)
		mainGroup.POST("/schedules/add", h.ScheduleAdd)
		mainGroup.POST("/schedules/:id/toggle", h.ScheduleToggle)
		mainGroup.POST("/schedules/:id/context", h.ScheduleContext)
		mainGroup.DELETE("/schedules/:id", h.ScheduleDelete)

		// Token Analytics & Leak Detection
		mainGroup.GET("/tokens", h.TokensPage)

		// Live Heartbeat Widget
		mainGroup.GET("/heartbeat", h.HeartbeatWidget)

		// Backup & Safety
		backupRoutes := mainGroup.Group("/backup", h.requirePanelAdmin)
		backupRoutes.GET("", h.BackupPage)
		backupRoutes.GET("/download", h.BackupDownload)
		backupRoutes.POST("/preview", h.BackupPreview)
		backupRoutes.POST("/restore", h.BackupRestore)
		mainGroup.POST("/safety/toggle", h.SafetyToggle)

		// System Settings & Dynamic Models
		mainGroup.GET("/settings", h.SettingsPage)
		mainGroup.POST("/settings/save", h.SettingsSave)
		mainGroup.GET("/settings/models", h.SettingsModels)
		mainGroup.GET("/settings/transcription/models", h.requirePanelAdmin, h.settingsTranscriptionModels)
		mainGroup.POST("/settings/transcription/test", h.requirePanelAdmin, h.settingsTranscriptionTest)
	}
}

func (h *WebHandler) ChatPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sessionID := c.DefaultQuery("session_id", "web-default")
	sessions, _ := h.agent.GetSessionStore().ListSessions(c.Request.Context())
	totalCount, _ := h.agent.GetSessionStore().GetHistoryCount(c.Request.Context(), sessionID)
	history, _ := h.agent.GetSessionStore().GetHistory(c.Request.Context(), sessionID, 60)
	if _, live := h.liveTurns.Load(sessionID); live {
		// The live bubble replays the current tool exchange itself.
		for len(history) > 0 {
			last := history[len(history)-1]
			if last.Role != llm.RoleTool && !(last.Role == llm.RoleAssistant && len(last.ToolCalls) > 0) {
				break
			}
			history = history[:len(history)-1]
			totalCount = -1
		}
	}
	renderTempl(c, http.StatusOK, templates.ChatPage(sessionID, sessions, history, totalCount, sidebarRevision(sessions), h.webUploadMiB(), h.agent.IsSessionRunning(sessionID), h.webSafetyRequests(c, sessionID)))
}

func (h *WebHandler) ChatNewSession(c *gin.Context) {
	newID := "chat-" + uuid.NewString()
	if err := h.agent.GetSessionStore().CreateSession(c.Request.Context(), newID, templates.GetLang(c.Request.Context())); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Redirect(http.StatusSeeOther, "/chat?session_id="+newID)
}

func (h *WebHandler) ChatDeleteSession(c *gin.Context) {
	sessionID := c.PostForm("session_id")
	if sessionID != "" && sessionID != "web-default" && !strings.HasPrefix(sessionID, "tg:") {
		if err := h.agent.DeleteSession(c.Request.Context(), sessionID); err != nil {
			c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), "Could not delete the conversation.", "حذف گفتگو انجام نشد."))
			return
		}
	}
	from := c.DefaultPostForm("from_session", "web-default")
	if from == sessionID {
		from = "web-default"
	}
	c.Redirect(http.StatusSeeOther, "/chat?session_id="+url.QueryEscape(from))
}

func (h *WebHandler) ChatSessionRename(c *gin.Context) {
	sessionID := c.PostForm("session_id")
	title := strings.TrimSpace(c.PostForm("title"))
	if sessionID == "" || len(sessionID) > 200 || title == "" || len([]rune(title)) > 80 {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Enter a title of 1–80 characters.", "عنوانی بین ۱ تا ۸۰ نویسه وارد کنید."))
		return
	}
	if err := h.agent.GetSessionStore().SetSessionTitle(c.Request.Context(), sessionID, title); err != nil {
		c.String(http.StatusServiceUnavailable, templates.T(c.Request.Context(), "Could not save the title.", "عنوان ذخیره نشد."))
		return
	}
	h.renderSessionTitle(c, title)
}

func (h *WebHandler) ChatSessionRenameAI(c *gin.Context) {
	sessionID := c.DefaultPostForm("session_id", "web-default")
	title, err := h.agent.GenerateSessionTitle(c.Request.Context(), sessionID)
	if err != nil {
		h.logger.Error("failed to generate session title with AI", map[string]any{"session_id": sessionID, "error": err.Error()})
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), "Could not generate a title.", "نتوانستم عنوانی بسازم."))
		return
	}
	h.renderSessionTitle(c, title)
}

func (h *WebHandler) renderSessionTitle(c *gin.Context, title string) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(html.EscapeString(title)))
}

func sidebarRevision(sessions []agent.SessionSummary) string {
	data, _ := json.Marshal(sessions)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (h *WebHandler) ChatStop(c *gin.Context) {
	sessionID := c.DefaultPostForm("session_id", "web-default")
	var stopped bool
	if c.PostForm("mode") == "steer" {
		stopped = h.agent.SteerSession(sessionID)
	} else {
		stopped = h.agent.CancelSession(sessionID)
	}

	totalCount, _ := h.agent.GetSessionStore().GetHistoryCount(c.Request.Context(), sessionID)
	c.JSON(http.StatusOK, gin.H{
		"stopped":     stopped,
		"session_id":  sessionID,
		"total_count": totalCount,
	})
}

func (h *WebHandler) ChatSync(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	sessionID := c.DefaultQuery("session_id", "web-default")
	afterCount, _ := strconv.Atoi(c.Query("after_count"))
	store := h.agent.GetSessionStore()
	total, err := store.GetHistoryCount(ctx, sessionID)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	sessions, err := store.ListSessions(ctx)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	running := h.agent.IsSessionRunning(sessionID)
	revision := sidebarRevision(sessions)
	_, live := h.liveTurns.Load(sessionID)
	result := gin.H{"live": live, "total_count": total, "running": running, "sidebar_revision": revision}
	var safetyHTML bytes.Buffer
	if err := templates.ChatSafetyRequests(sessionID, h.webSafetyRequests(c, sessionID)).Render(ctx, &safetyHTML); err == nil {
		result["safety_html"] = safetyHTML.String()
	}
	if revision != c.Query("sidebar") {
		var buf bytes.Buffer
		if err := templates.ChatSessionRows(sessionID, sessions).Render(ctx, &buf); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		result["sidebar_html"] = buf.String()
	}
	if !running && total != afterCount {
		history, err := store.GetHistory(ctx, sessionID, 60)
		if err != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		var buf bytes.Buffer
		if err := templates.ChatTranscript(history).Render(ctx, &buf); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		result["html"] = buf.String()
	}
	c.JSON(http.StatusOK, result)
}

func (h *WebHandler) ChatDownloadFile(c *gin.Context) {
	requestPath := c.Query("path")
	if requestPath == "" {
		c.Status(http.StatusBadRequest)
		return
	}
	workspace := "workspace"
	if h.env != nil && h.env.WorkspaceDir != "" {
		workspace = h.env.WorkspaceDir
	}
	rootPath, err := filepath.Abs(workspace)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	relative := filepath.Clean(requestPath)
	absolute, err := filepath.Abs(requestPath)
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	// Older attachments store a workspace-prefixed path; newer links can use a relative path.
	if fromRoot, err := filepath.Rel(rootPath, absolute); err == nil && filepath.IsLocal(fromRoot) {
		relative = fromRoot
	}
	if !filepath.IsLocal(relative) {
		c.Status(http.StatusForbidden)
		return
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer root.Close()
	beforeOpen, err := root.Stat(relative)
	if err != nil || !beforeOpen.Mode().IsRegular() {
		c.Status(http.StatusNotFound)
		return
	}
	file, err := root.Open(relative)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		c.Status(http.StatusNotFound)
		return
	}
	kind := "attachment"
	if c.Query("preview") == "1" {
		switch strings.ToLower(filepath.Ext(info.Name())) {
		case ".jpg", ".jpeg", ".png", ".gif", ".webp":
			kind = "inline"
		}
	}
	c.Header("Content-Disposition", mime.FormatMediaType(kind, map[string]string{"filename": info.Name()}))
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	if kind == "attachment" {
		c.Header("Content-Type", "application/octet-stream")
	}
	http.ServeContent(c.Writer, c.Request, info.Name(), info.ModTime(), file)
}

func (h *WebHandler) ChatSend(c *gin.Context) {
	submission, err := h.receiveChatSubmission(c)
	if err != nil {
		h.writeChatUploadError(c, err)
		return
	}
	received := submission.files
	sessionID := submission.sessionID
	if sessionID == "" {
		sessionID = "web-default"
	}
	message := strings.TrimSpace(submission.message)
	if !agent.HasMessageText(message) && len(received) == 0 {
		c.Status(http.StatusBadRequest)
		return
	}

	isStream := c.Query("stream") == "1" || submission.stream == "1" || strings.Contains(c.GetHeader("Accept"), "text/event-stream")

	// Immediate Stop / Cancel Slash Command
	if len(received) == 0 && (message == "/stop" || message == "/cancel") {
		stopped := h.agent.CancelSession(sessionID)
		reply := "⏹️ پردازش با موفقیت متوقف شد."
		if !stopped {
			reply = "هیچ پردازش فعالی برای متوقف کردن وجود ندارد."
		}
		if isStream {
			c.Header("Content-Type", "text/event-stream")
			var buf bytes.Buffer
			_ = templates.ChatMessageItem("assistant", reply, nil).Render(c.Request.Context(), &buf)
			b, _ := json.Marshal(buf.String())
			fmt.Fprintf(c.Writer, "event: done\ndata: %s\n\n", string(b))
			return
		}
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Writer.WriteString(`<div id="pending-thinking-bubble" hx-swap-oob="delete"></div>`)
		renderMultiple(c, http.StatusOK, templates.ChatMessageItem("assistant", reply, nil))
		return
	}

	if len(received) == 0 && strings.HasPrefix(message, "/") {
		if role, reply := h.handleWebSlashCommand(c.Request.Context(), sessionID, message); role != "" {
			if isStream {
				c.Header("Content-Type", "text/event-stream")
				var buf bytes.Buffer
				_ = templates.ChatMessageItem(role, reply, nil).Render(c.Request.Context(), &buf)
				b, _ := json.Marshal(buf.String())
				fmt.Fprintf(c.Writer, "event: done\ndata: %s\n\n", string(b))
				return
			}
			c.Header("Content-Type", "text/html; charset=utf-8")
			c.Writer.WriteString(`<div id="pending-thinking-bubble" hx-swap-oob="delete"></div>`)
			renderMultiple(c, http.StatusOK, templates.ChatMessageItem(role, reply, nil))
			return
		}
	}

	// Web turns survive disconnect and a new submission interrupts an active turn.
	turnCtx := agent.WithInterruptingTurn(agent.WithSessionLanguage(context.Background(), templates.GetLang(c.Request.Context())))
	if len(received) > 0 {
		turnCtx = attachments.WithTurn(turnCtx, attachments.TurnInput{Files: received, Workspace: h.attachmentWorkspace(), Transcriber: h.transcriptionSettings().Transcriber()})
	}
	value, _ := c.Get("web_roles")
	roles, _ := value.([]string)
	if slices.Contains(roles, "admin") {
		turnCtx = tools.WithAdminSessionHistory(turnCtx, sessionID)
		turnCtx = safety.WithWebApprovalRequests(turnCtx)
		turnCtx = agent.WithBackgroundReview(turnCtx)
	}

	if isStream {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")

		turn := &chatLiveTurn{changed: make(chan struct{})}
		h.liveTurns.Store(sessionID, turn)
		defer func() { turn.finish(); h.liveTurns.CompareAndDelete(sessionID, turn) }()
		viewCtx := context.WithoutCancel(c.Request.Context())
		flusher, hasFlusher := c.Writer.(http.Flusher)
		sendSSE := func(event string, data any) {
			frame := turn.publish(event, data)
			if c.Request.Context().Err() != nil {
				return
			}
			_, _ = c.Writer.WriteString(frame)
			if hasFlusher {
				flusher.Flush()
			}
		}

		if len(received) > 0 {
			sendSSE("attachments_received", nil)
		}

		var call agent.ToolExecutionRecord
		resp, err := h.agent.ProcessStream(turnCtx, sessionID, message, func(ev agent.AgentEvent) error {
			if ev.Type == agent.EventToolCall || ev.Type == agent.EventToolResult {
				complete := ev.Type == agent.EventToolResult
				if complete {
					call.Result = ev.ToolResult
				} else {
					call = agent.ToolExecutionRecord{Name: ev.ToolName, Arguments: ev.ToolArgs}
				}
				var buf bytes.Buffer
				if err := templates.ToolCallDetail(call, complete).Render(viewCtx, &buf); err == nil {
					sendSSE("steps", gin.H{"html": buf.String(), "complete": complete})
				}
			}
			if ev.Type == agent.EventToolResult && ev.ToolName == "whiteboard" {
				if board, ok := templates.ParseWhiteboardResult(ev.ToolResult); ok {
					var buf bytes.Buffer
					if err := templates.WhiteboardBlock(board).Render(viewCtx, &buf); err == nil {
						sendSSE("whiteboard", buf.String())
					}
				}
			}
			return nil
		})

		if err != nil {
			h.logger.Error("web chat stream error", map[string]any{"error": err.Error()})
			reply := "⚠️ خطا در پردازش: " + err.Error()
			var buf bytes.Buffer
			_ = templates.ChatMessageItem("assistant", reply, nil).Render(viewCtx, &buf)
			sendSSE("done", gin.H{"html": buf.String(), "total_count": 0})
			return
		}

		var buf bytes.Buffer
		_ = templates.ChatMessageItem("assistant", resp.Content, resp.ToolCalls).Render(viewCtx, &buf)
		totalCount, _ := h.agent.GetSessionStore().GetHistoryCount(context.Background(), sessionID)
		sendSSE("done", gin.H{"html": buf.String(), "total_count": totalCount})
		h.agent.CompleteBackgroundReview(turnCtx, resp)
		return
	}

	resp, err := h.agent.Process(turnCtx, sessionID, message)
	if err != nil {
		h.logger.Error("web chat error", map[string]any{"error": err.Error()})
		reply := "⚠️ خطا در پردازش: " + err.Error()
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Writer.WriteString(`<div id="pending-thinking-bubble" hx-swap-oob="delete"></div>`)
		renderMultiple(c, http.StatusOK, templates.ChatMessageItem("assistant", reply, nil))
		return
	}

	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteString(`<div id="pending-thinking-bubble" hx-swap-oob="delete"></div>`)
	renderMultiple(c, http.StatusOK, templates.ChatMessageItem("assistant", resp.Content, resp.ToolCalls))
	h.agent.CompleteBackgroundReview(turnCtx, resp)
}

func (h *WebHandler) handleWebSlashCommand(ctx context.Context, sessionID, message string) (string, string) {
	fields := strings.Fields(message)
	if len(fields) == 0 {
		return "", ""
	}
	cmd := strings.ToLower(fields[0])
	if idx := strings.Index(cmd, "@"); idx != -1 {
		cmd = cmd[:idx]
	}

	switch cmd {
	case "/start", "/help":
		isRtl := templates.IsRTL(ctx)
		if isRtl {
			reply := "👋 **سلام! من لیلی (Lili) هستم.**\n\n" +
				"همراه و همکار هوشمند شما، مجهز به ابزارهای تحلیل، کدنویسی، جستجو و تصویرسازی.\n\n" +
				"📋 **دستورات پرکاربرد وب:**\n" +
				"• `/clear` یا `/reset` : پاکسازی کامل تاریخچه این گفتگو\n" +
				"• `/compact` : فشرده‌سازی و خلاصه‌سازی هوشمند تاریخچه این چت\n" +
				"• `/learn [موضوع]` : یادگیری فعال و استخراج خودکار ترجیحات جدید در حافظه\n" +
				"• `/memory` : مشاهده فکت‌های ذخیره‌شده در حافظه بلندمدت\n" +
				"• `/refresh_memory` : به‌روزرسانی حافظه سنجاق‌شده برای این گفتگو\n" +
				"• `/remember <متن>` : ثبت دستی یک فکت پایدار جدید در حافظه\n" +
				"• `/status` : وضعیت سشن، تعداد پیام‌ها و توکن‌های تخمینی\n" +
				"• `/prompt` : بررسی تفکیک پرامپت، کش سیستم و لینک به پنل شفافیت پرامپت"
			return llm.RoleAssistant, reply
		}
		reply := "👋 **Hello! I'm Lili.**\n\n" +
			"Your intelligent companion and engineer equipped with Python/Bash execution, live web search, whiteboard visualizer, and persistent memory.\n\n" +
			"📋 **Available Slash Commands:**\n" +
			"• `/clear` or `/reset` : Clear this session's conversation history\n" +
			"• `/compact` : Intelligently summarize and compress chat history\n" +
			"• `/learn [topic]` : Active self-learning to extract preferences into memory\n" +
			"• `/memory` : View facts stored in persistent long-term memory\n" +
			"• `/refresh_memory` : Refresh pinned memory for this chat\n" +
			"• `/remember <fact>` : Save a new fact to persistent memory\n" +
			"• `/status` : Session stats, message count, and estimated tokens\n" +
			"• `/prompt` : Inspect prompt breakdown and cache efficiency"
		return llm.RoleAssistant, reply

	case "/clear", "/reset":
		_ = h.agent.ClearSession(ctx, sessionID)
		return llm.RoleAssistant, "🧹 " + templates.T(ctx, "Conversation history successfully cleared for this session.", "تاریخچه گفتگوی این سشن با موفقیت پاکسازی شد.")

	case "/compact", "/compress":
		heading := "**" + templates.T(ctx, "Context compacted", "کانتکست فشرده شد") + "**"
		summary, err := h.agent.CompressSessionWithNotice(context.WithoutCancel(ctx), sessionID, heading)
		if err != nil {
			return agent.RoleCompactionNotice, templates.T(ctx, "Could not compact context: ", "فشرده‌سازی کانتکست انجام نشد: ") + err.Error()
		}
		if summary == "" {
			return agent.RoleCompactionNotice, templates.T(ctx, "There are no older messages left to compact.", "پیام قدیمی دیگری برای فشرده‌سازی باقی نمانده است.")
		}
		return agent.RoleCompactionNotice, heading + "\n\n" + summary

	case "/memory", "/facts":
		memories, err := h.agent.GetMemoryManager().List(ctx, 20)
		if err != nil || len(memories) == 0 {
			return llm.RoleAssistant, "📭 " + templates.T(ctx, "No facts stored in long-term memory yet.", "هیچ فکت یا حافظه‌ای در سیستم ثبت نشده است.")
		}
		var sb strings.Builder
		sb.WriteString("🧠 **" + templates.T(ctx, "Persistent Long-term Memories:", "حافظه‌های پایدار ثبت‌شده:") + "**\n\n")
		for i, mem := range memories {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, mem))
		}
		return llm.RoleAssistant, sb.String()

	case "/refresh_memory":
		if err := h.agent.RefreshSessionPinnedMemory(ctx, sessionID); err != nil {
			h.logger.Warn("could not refresh pinned memory", map[string]any{"session_id": sessionID, "error": err.Error()})
			return llm.RoleAssistant, templates.T(ctx, "Could not refresh pinned memory. Try again.", "حافظهٔ سنجاق‌شده به‌روز نشد. دوباره امتحان کنید.")
		}
		return llm.RoleAssistant, templates.T(ctx, "Pinned memory refreshed for this chat.", "حافظهٔ سنجاق‌شده برای این گفتگو به‌روز شد.")

	case "/remember":
		if len(fields) < 2 {
			return llm.RoleAssistant, templates.T(ctx, "Please provide the fact to remember:\nExample: `/remember I love writing Go and Python`", "لطفاً متنی که می‌خواهید به خاطر بسپرم را بعد از دستور بنویسید:\nمثال: `/remember من عاشق پایتون و زبان Go هستم`")
		}
		fact := strings.TrimSpace(strings.TrimPrefix(message, fields[0]))
		if err := h.agent.GetMemoryManager().Save(scheduler.WithSession(ctx, sessionID), fact); err != nil {
			return llm.RoleAssistant, "❌ " + err.Error()
		}
		return llm.RoleAssistant, "✅ " + templates.T(ctx, "Fact saved to persistent memory:\n«"+fact+"»", "فکت با موفقیت در حافظه پایدار ثبت شد:\n«"+fact+"»")

	case "/learn":
		topic := strings.TrimSpace(strings.TrimPrefix(message, fields[0]))
		lang := "en"
		if templates.IsRTL(ctx) {
			lang = "fa"
		}
		savedItems, purgedCount, err := h.agent.LearnFromSession(ctx, sessionID, topic, lang)
		if err != nil {
			return llm.RoleAssistant, "❌ " + err.Error()
		}

		reply := "🧠 **" + templates.T(ctx, "Active learning completed and updated:", "دانش و ترجیحات جدید در حافظه ثبت شد:") + "**\n\n"
		if len(savedItems) > 0 {
			reply += strings.Join(savedItems, "\n")
		} else {
			reply += templates.T(ctx, "No new persistent preferences or facts found beyond existing knowledge.", "نکته جدیدی فراتر از دانش قبلی یافت نشد.")
		}
		if purgedCount > 0 {
			reply += fmt.Sprintf("\n\n🧹 *"+templates.T(ctx, "%d obsolete facts were pruned from memory.", "تعداد %d فکت منسوخ و متناقض قبلی از حافظه پاکسازی شدند.")+"*", purgedCount)
		}
		return llm.RoleAssistant, reply

	case "/status":
		count, _ := h.agent.GetSessionStore().GetHistoryCount(ctx, sessionID)
		tokens, _ := h.agent.GetSessionStore().GetSessionEstimatedTokens(ctx, sessionID)
		isRtl := templates.IsRTL(ctx)
		if isRtl {
			statusMsg := fmt.Sprintf("📊 **وضعیت سشن جاری:**\n\n"+
				"• **سشن ID:** `%s`\n"+
				"• **تعداد پیام‌های تاریخچه:** `%d`\n"+
				"• **توکن‌های تخمینی فعلی:** `%d`\n"+
				"• **آستانه فشرده‌سازی خودکار:** `%d` توکن",
				sessionID, count, tokens, h.agent.GetConfig().AutoCompressTokens)
			return llm.RoleAssistant, statusMsg
		}
		statusMsg := fmt.Sprintf("📊 **Current Session Status:**\n\n"+
			"• **Session ID:** `%s`\n"+
			"• **History Message Count:** `%d`\n"+
			"• **Estimated Tokens:** `%d`\n"+
			"• **Auto-Compress Threshold:** `%d` tokens",
			sessionID, count, tokens, h.agent.GetConfig().AutoCompressTokens)
		return llm.RoleAssistant, statusMsg

	case "/prompt":
		inspection, err := h.agent.InspectSessionPrompt(agent.WithSessionLanguage(ctx, templates.GetLang(ctx)), sessionID, "")
		if err != nil {
			return llm.RoleAssistant, "❌ " + err.Error()
		}
		isRtl := templates.IsRTL(ctx)
		if isRtl {
			summary := fmt.Sprintf("🔍 **وضعیت پرامپت این سشن:**\n\n"+
				"• **کل توکن‌های تخمینی:** `%d`\n"+
				"• **توکن‌های قابل کش (Prefix):** `%d` (%.1f%%)\n"+
				"• **توکن‌های متغیر و پویا:** `%d`\n"+
				"• **تعداد بخش‌های پرامپت:** `%d`\n\n"+
				"👉 [مشاهده پنل و تحلیل کامل پرامپت در صفحه اختصاصی](/prompt?session_id=%s)",
				inspection.TotalEstimatedTokens,
				inspection.CacheableTokens,
				inspection.CacheRatioPercentage,
				inspection.DynamicTokens,
				len(inspection.Sections),
				sessionID,
			)
			return llm.RoleAssistant, summary
		}
		summary := fmt.Sprintf("🔍 **Session Prompt Status:**\n\n"+
			"• **Total Estimated Tokens:** `%d`\n"+
			"• **Cacheable Tokens (Prefix):** `%d` (%.1f%%)\n"+
			"• **Dynamic Suffix Tokens:** `%d`\n"+
			"• **Prompt Sections:** `%d`\n\n"+
			"👉 [Open full Prompt Transparency page](/prompt?session_id=%s)",
			inspection.TotalEstimatedTokens,
			inspection.CacheableTokens,
			inspection.CacheRatioPercentage,
			inspection.DynamicTokens,
			len(inspection.Sections),
			sessionID,
		)
		return llm.RoleAssistant, summary

	case "/title", "/rename":
		title, err := h.agent.GenerateSessionTitle(ctx, sessionID)
		if err != nil {
			return llm.RoleAssistant, "❌ " + templates.T(ctx, "Failed to generate AI title: ", "خطا در نام‌گذاری با هوش مصنوعی: ") + err.Error()
		}
		return llm.RoleAssistant, fmt.Sprintf("✨ **%s** «%s»",
			templates.T(ctx, "Session title updated with AI:", "عنوان این سشن با هوش مصنوعی تنظیم شد:"),
			title,
		)

	default:
		return "", ""
	}
}

func (h *WebHandler) getLang(c *gin.Context) string {
	if l, ok := c.Request.Context().Value(templates.LangKey).(string); ok && l != "" {
		return l
	}
	if cookie, err := c.Cookie(middleware.CookieName(c, "agent_lang")); err == nil && cookie != "" {
		return cookie
	}
	if h.agent != nil && h.agent.GetConfig().DefaultLanguage != "" {
		return h.agent.GetConfig().DefaultLanguage
	}
	return "en"
}

// LangMiddleware attaches the preferred language to request context
func (h *WebHandler) LangMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		lang := c.Query("lang")
		if lang == "" {
			if cookie, err := c.Cookie(middleware.CookieName(c, "agent_lang")); err == nil && cookie != "" {
				lang = cookie
			} else if h.settingsStore != nil && h.settingsStore.Get().DefaultLanguage != "" {
				lang = h.settingsStore.Get().DefaultLanguage
			} else if h.env != nil && h.env.AgentDefaultLanguage != "" {
				lang = h.env.AgentDefaultLanguage
			} else {
				lang = "en"
			}
		} else {
			c.SetCookie(middleware.CookieName(c, "agent_lang"), lang, 3600*24*365, "/", "", false, false)
		}
		lang = strings.ToLower(lang)
		ctx := context.WithValue(c.Request.Context(), templates.LangKey, lang)
		ctx = context.WithValue(ctx, "lang", lang)
		if sessionID := c.Query(templates.PanelChatSessionParam); sessionID != "" {
			ctx = context.WithValue(ctx, templates.PanelChatSessionKey, sessionID)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func (h *WebHandler) ChatClear(c *gin.Context) {
	sessionID := c.DefaultQuery("session_id", "web-default")
	if err := h.agent.ClearSession(c.Request.Context(), sessionID); err != nil {
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), "Could not clear the conversation.", "پاک‌کردن پیام‌های گفتگو انجام نشد."))
		return
	}
	msg := templates.T(c.Request.Context(), "Conversation messages cleared.", "پیام‌های گفتگو پاک شدند.")
	c.String(http.StatusOK, fmt.Sprintf(`<div class="bubble-assistant" style="text-align: center; margin: 2rem auto; max-width: 400px;">%s</div><div id="new-messages"></div>`, msg))
}

func (h *WebHandler) PromptPage(c *gin.Context) {
	store := h.agent.GetSessionStore()
	sessionID := strings.TrimSpace(c.Query("session_id"))
	if sessionID == "" {
		sessionID, _ = store.LatestCreatedSession(c.Request.Context())
		if sessionID == "" {
			sessionID = "web-default"
		}
	}
	sessions, _ := store.ListSessions(c.Request.Context())

	pm := h.agent.GetPromptManager()
	ctx := c.Request.Context()
	inspection, err := h.agent.InspectSessionPrompt(agent.WithSessionLanguage(ctx, templates.GetLang(ctx)), sessionID, "")
	if err != nil {
		h.logger.Error("failed to inspect session prompt", map[string]any{"error": err})
		c.String(http.StatusInternalServerError, templates.T(ctx, "Could not inspect the prompt.", "نمایش پرامپت انجام نشد."))
		return
	}

	var sections []types.PromptSectionItem
	for _, s := range inspection.Sections {
		sections = append(sections, types.PromptSectionItem{
			Name:            s.Name,
			Content:         s.Content,
			EstimatedTokens: s.TokenCount,
			IsCacheable:     s.IsCacheable,
		})
	}

	res := types.PromptInspectResponse{
		SoulFilePath: pm.GetSoulFilePath(),
		SoulSource:   pm.SoulSource(),
		DefaultSoul:  pm.DefaultSoul(),
		SoulContent:  pm.GetSoul(),
		SystemPrompt: inspection.RawMessages[0].Content,
		Sections:     sections,
		CacheTier: types.CacheTierSummary{
			StaticPrefixTokens:  inspection.CacheableTokens,
			DynamicSuffixTokens: inspection.DynamicTokens,
			EstimatedTotal:      inspection.TotalEstimatedTokens,
			CacheablePercentage: inspection.CacheRatioPercentage,
		},
	}

	// Pre-load prompt preview with the session's actual history
	previewInspection := inspection
	var previewMessages []types.PreviewMessage
	for _, m := range previewInspection.RawMessages {
		tokens := prompt.EstimateTokens(m.Content)
		previewMessages = append(previewMessages, types.PreviewMessage{
			Role:            m.Role,
			Content:         m.Content,
			EstimatedTokens: tokens,
			Cacheable:       m.Role == "system",
		})
	}
	previewResp := types.PromptPreviewResponse{
		Messages:             previewMessages,
		Sections:             sections,
		CacheTier:            res.CacheTier,
		TotalEstimatedTokens: previewInspection.TotalEstimatedTokens,
	}

	renderTempl(c, http.StatusOK, templates.PromptPage(res, sessionID, sessions, previewResp))
}

func (h *WebHandler) PromptSave(c *gin.Context) {
	content := c.PostForm("content")
	pm := h.agent.GetPromptManager()
	if err := pm.UpdateSoul(content); err != nil {
		c.String(http.StatusInternalServerError, `<span class="tag tag-danger">`+templates.T(c.Request.Context(), "Error saving persona", "خطا در ذخیره فایل")+`</span>`)
		return
	}
	c.String(http.StatusOK, `<span class="tag tag-success">`+templates.T(c.Request.Context(), "Persona saved", "پرسونا ذخیره شد")+
		`</span><span id="soul-source" class="tag tag-accent" hx-swap-oob="outerHTML">`+html.EscapeString(pm.SoulSource())+`</span>`)
}

func (h *WebHandler) PromptPreview(c *gin.Context) {
	sessionID := c.DefaultPostForm("session_id", "web-default")
	message := c.PostForm("message")
	inspection, err := h.agent.InspectSessionPrompt(agent.WithSessionLanguage(c.Request.Context(), templates.GetLang(c.Request.Context())), sessionID, message)
	if err != nil {
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), "Error previewing prompt", "خطا در پیش‌نمایش پرامپت"))
		return
	}

	var messages []types.PreviewMessage
	for _, m := range inspection.RawMessages {
		tokens := prompt.EstimateTokens(m.Content)
		messages = append(messages, types.PreviewMessage{
			Role:            m.Role,
			Content:         m.Content,
			EstimatedTokens: tokens,
			Cacheable:       m.Role == "system",
		})
	}

	var sections []types.PromptSectionItem
	for _, s := range inspection.Sections {
		sections = append(sections, types.PromptSectionItem{
			Name:            s.Name,
			Content:         s.Content,
			EstimatedTokens: s.TokenCount,
			IsCacheable:     s.IsCacheable,
		})
	}

	resp := types.PromptPreviewResponse{
		Messages: messages,
		Sections: sections,
		CacheTier: types.CacheTierSummary{
			StaticPrefixTokens:  inspection.CacheableTokens,
			DynamicSuffixTokens: inspection.DynamicTokens,
			EstimatedTotal:      inspection.TotalEstimatedTokens,
			CacheablePercentage: inspection.CacheRatioPercentage,
		},
		TotalEstimatedTokens: inspection.TotalEstimatedTokens,
	}

	renderTempl(c, http.StatusOK, templates.PromptPreviewSnippet(resp))
}

func (h *WebHandler) ToolsPage(c *gin.Context) {
	reg := h.agent.GetToolsRegistry()
	var toolsList []types.ToolInfo
	for _, def := range reg.Definitions() {
		toolsList = append(toolsList, types.ToolInfo{
			Name:        def.Function.Name,
			Description: def.Function.Description,
			Parameters:  def.Function.Parameters,
		})
	}
	renderTempl(c, http.StatusOK, templates.ToolsPage(toolsList))
}

func (h *WebHandler) MemoriesPage(c *gin.Context) {
	var items []tools.MemoryItem
	var err error
	if query := strings.TrimSpace(c.Query("q")); query != "" {
		items, err = h.agent.GetMemoryManager().SearchItems(c.Request.Context(), query)
	} else {
		items, err = h.agent.GetMemoryManager().ListItems(c.Request.Context(), 100)
	}
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	limit := settings.DefaultPinnedMemoryChars
	if h.settingsStore != nil {
		limit = h.settingsStore.Get().PinnedMemoryChars
	}
	renderTempl(c, http.StatusOK, templates.MemoriesPage(items, limit))
}

func writeMemoryError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	switch {
	case errors.Is(err, tools.ErrInvalidFact):
		c.String(http.StatusBadRequest, templates.T(ctx, "Enter a fact of 1–180 characters.", "هر نکته باید بین ۱ تا ۱۸۰ نویسه باشد."))
	case errors.Is(err, tools.ErrPinLimit):
		c.String(http.StatusConflict, templates.T(ctx, "Pinned facts exceed the character limit set in Settings. Shorten a pinned fact or unpin one to make room.", "مجموع متن نکته‌های سنجاق‌شده از سقف تعیین‌شده در تنظیمات بیشتر است. برای آزاد کردن فضا یک نکته را کوتاه کنید یا از سنجاق خارج کنید."))
	case errors.Is(err, sql.ErrNoRows):
		c.String(http.StatusNotFound, templates.T(ctx, "Memory not found.", "یادداشت پیدا نشد."))
	default:
		c.String(http.StatusInternalServerError, templates.T(ctx, "Could not save the memory.", "ذخیرهٔ یادداشت ممکن نشد."))
	}
}

func (h *WebHandler) MemoryAdd(c *gin.Context) {
	item, err := h.agent.GetMemoryManager().SaveNew(c.Request.Context(), c.PostForm("content"))
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	if item == nil {
		c.Status(http.StatusNoContent)
		return
	}
	renderTempl(c, http.StatusOK, templates.MemoryCard(*item, 1))
}

func (h *WebHandler) MemoryUpdate(c *gin.Context) {
	id := c.Param("id")
	if err := h.agent.GetMemoryManager().Update(c.Request.Context(), id, c.PostForm("content")); err != nil {
		writeMemoryError(c, err)
		return
	}
	h.renderMemoryCard(c, id)
}

func (h *WebHandler) MemoryPin(c *gin.Context) {
	id := c.Param("id")
	pinned, err := strconv.ParseBool(c.Query("pinned"))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if err := h.agent.GetMemoryManager().SetPinned(c.Request.Context(), id, pinned); err != nil {
		writeMemoryError(c, err)
		return
	}
	h.renderMemoryCard(c, id)
}

func (h *WebHandler) renderMemoryCard(c *gin.Context, id string) {
	item, err := h.agent.GetMemoryManager().Item(c.Request.Context(), id)
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	renderTempl(c, http.StatusOK, templates.MemoryCard(item, 1))
}

func (h *WebHandler) MemoryDelete(c *gin.Context) {
	id := c.Param("id")
	if id != "" {
		_ = h.agent.GetMemoryManager().Delete(c.Request.Context(), id)
	}
	c.Status(http.StatusOK)
}

func (h *WebHandler) MemoryClearAll(c *gin.Context) {
	_ = h.agent.GetMemoryManager().ClearAll(c.Request.Context())
	c.Redirect(http.StatusSeeOther, "/memories")
}

func (h *WebHandler) SchedulesPage(c *gin.Context) {
	var jobs []scheduler.Job
	if h.schedulerMgr != nil {
		var err error
		jobs, err = h.schedulerMgr.ListAll(c.Request.Context())
		if err != nil {
			h.logger.Error("failed to list schedules", map[string]any{"error": err.Error()})
		}
	}
	renderTempl(c, http.StatusOK, templates.SchedulesPage(jobs))
}

func (h *WebHandler) ScheduleAdd(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.String(http.StatusInternalServerError, "Scheduler not initialized")
		return
	}

	taskPrompt := strings.TrimSpace(c.PostForm("task_prompt"))
	schedType := c.DefaultPostForm("type", "cron")
	cronExpr := strings.TrimSpace(c.PostForm("cron_expr"))
	runAtStr := strings.TrimSpace(c.PostForm("run_at"))
	sessionID := strings.TrimSpace(c.DefaultPostForm("session_id", "web-default"))

	if taskPrompt == "" {
		c.String(http.StatusBadRequest, "دستور تسک نمی‌تواند خالی باشد")
		return
	}

	var job *scheduler.Job
	var err error

	if schedType == "reminder" {
		var runAt time.Time
		runAt, err = time.Parse("2006-01-02T15:04", runAtStr)
		if err != nil {
			runAt, err = time.Parse(time.RFC3339, runAtStr)
		}
		if err != nil {
			c.String(http.StatusBadRequest, "فرمت تاریخ یا زمان نامعتبر است: "+err.Error())
			return
		}
		job, err = h.schedulerMgr.CreateReminder(c.Request.Context(), sessionID, 0, 0, taskPrompt, runAt.UTC())
	} else {
		if cronExpr == "" {
			cronExpr = "*/30 * * * *"
		}
		job, err = h.schedulerMgr.Create(c.Request.Context(), scheduler.Job{
			SessionID: sessionID, TaskPrompt: taskPrompt, Mode: scheduler.ModeTask, CronExpr: cronExpr,
			ContextMode: scheduler.ContextMode(c.PostForm("context_mode")),
		})
	}

	if err != nil {
		h.logger.Error("failed to create schedule", map[string]any{"error": err.Error()})
		c.String(http.StatusBadRequest, "خطا در ثبت زمان‌بندی: "+err.Error())
		return
	}

	renderTempl(c, http.StatusOK, templates.ScheduleRow(*job))
}

func (h *WebHandler) ScheduleToggle(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	id := c.Param("id")
	if err := h.schedulerMgr.TogglePause(c.Request.Context(), id); err != nil {
		c.String(http.StatusInternalServerError, "خطا در تغییر وضعیت: "+err.Error())
		return
	}
	h.renderScheduleRow(c, id)
}

func (h *WebHandler) ScheduleContext(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	id := c.Param("id")
	if err := h.schedulerMgr.UpdateContext(c.Request.Context(), id, "", scheduler.ContextMode(c.PostForm("context_mode"))); err != nil {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Could not save schedule context.", "زمینهٔ برنامه ذخیره نشد."))
		return
	}
	h.renderScheduleRow(c, id)
}

func (h *WebHandler) renderScheduleRow(c *gin.Context, id string) {
	jobs, err := h.schedulerMgr.ListAll(c.Request.Context())
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	for _, job := range jobs {
		if job.ID == id {
			renderTempl(c, http.StatusOK, templates.ScheduleRow(job))
			return
		}
	}
	c.Status(http.StatusNotFound)
}

func (h *WebHandler) ScheduleDelete(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	id := c.Param("id")
	if err := h.schedulerMgr.Delete(c.Request.Context(), id); err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	c.Status(http.StatusOK)
}

func (h *WebHandler) TokensPage(c *gin.Context) {
	tracker := h.agent.GetTokenTracker()
	var summary agent.TokenStatsSummary
	var logs []agent.TokenLogEntry
	if tracker != nil {
		var err error
		summary, err = tracker.GetSummary(c.Request.Context())
		if err != nil {
			h.logger.Warn("failed to get token summary", map[string]any{"error": err.Error()})
		}
		logs, _ = tracker.ListRecent(c.Request.Context(), 50)
	}
	renderTempl(c, http.StatusOK, templates.TokensPage(summary, logs))
}

func (h *WebHandler) HeartbeatWidget(c *gin.Context) {
	status := h.agent.GetStatus()
	renderTempl(c, http.StatusOK, templates.HeartbeatWidget(status))
}

func (h *WebHandler) requirePanelAdmin(c *gin.Context) {
	if h.authService != nil {
		value, _ := c.Get("web_roles")
		roles, _ := value.([]string)
		if !slices.Contains(roles, "admin") {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
	}
	c.Next()
}

func (h *WebHandler) backupDBPath() string {
	if h.env != nil && h.env.DBPath != "" {
		return h.env.DBPath
	}
	return filepath.Join("data", "lili.db")
}

func (h *WebHandler) BackupPage(c *gin.Context) {
	renderTempl(c, http.StatusOK, templates.BackupPage(h.backupDBPath(), nil, "", false))
}

func (h *WebHandler) BackupDownload(c *gin.Context) {
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="lili-backup-%s.zip"`, time.Now().UTC().Format("20060102-150405")))
	c.Header("Content-Type", "application/zip")
	if err := backup.CreateZip(c.Request.Context(), h.backupDBPath(), c.Writer); err != nil {
		h.logger.Error("failed to export backup", map[string]any{"error": err.Error()})
		if !c.Writer.Written() {
			c.Header("Content-Disposition", "")
			c.String(http.StatusInternalServerError, "Backup export failed")
		}
	}
}

func (h *WebHandler) BackupPreview(c *gin.Context) {
	dbPath := h.backupDBPath()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, backup.MaxUpload+(1<<20))
	err := c.Request.ParseMultipartForm(1 << 20)
	form := c.Request.MultipartForm
	if form != nil {
		defer form.RemoveAll()
	}
	if err != nil {
		renderTempl(c, http.StatusBadRequest, templates.BackupPage(dbPath, nil, err.Error(), true))
		return
	}
	files := form.File["backup_file"]
	if len(form.File) != 1 || len(files) != 1 {
		renderTempl(c, http.StatusBadRequest, templates.BackupPage(dbPath, nil, "Upload exactly one backup file.", true))
		return
	}
	input, err := files[0].Open()
	if err != nil {
		renderTempl(c, http.StatusBadRequest, templates.BackupPage(dbPath, nil, err.Error(), true))
		return
	}
	defer input.Close()
	preview, err := backup.Stage(c.Request.Context(), dbPath, input)
	if err != nil {
		renderTempl(c, http.StatusBadRequest, templates.BackupPage(dbPath, nil, err.Error(), true))
		return
	}
	renderTempl(c, http.StatusOK, templates.BackupPage(dbPath, &preview, "", false))
}

func (h *WebHandler) BackupRestore(c *gin.Context) {
	dbPath := h.backupDBPath()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err := backup.Confirm(c.Request.Context(), dbPath, c.PostForm("preview_id")); err != nil {
		renderTempl(c, http.StatusBadRequest, templates.BackupPage(dbPath, nil, err.Error(), true))
		return
	}
	msg := templates.T(c.Request.Context(),
		"Restore queued for the next service restart. The current database will be backed up first.",
		"بازگردانی برای راه‌اندازی مجدد سرویس ثبت شد. ابتدا از دیتابیس فعلی نسخهٔ پشتیبان گرفته می‌شود.")
	renderTempl(c, http.StatusOK, templates.BackupPage(dbPath, nil, msg, false))
}

func (h *WebHandler) SafetyToggle(c *gin.Context) {
	if h.safetyMgr != nil {
		h.safetyMgr.SetEnabled(!h.safetyMgr.IsEnabled())
	}
	h.BackupPage(c)
}

func (h *WebHandler) SettingsPage(c *gin.Context) {
	st := settings.Settings{
		ScheduleTimeouts:     settings.DefaultScheduleTimeouts(),
		DefaultLanguage:      "en",
		RouterModel:          "anthropic/claude-3.5-sonnet",
		ContextWindow:        128000,
		CompactRatio:         0.50,
		MaxHistoryTurns:      100,
		AutoCompressTokens:   64000,
		MaxToolIterations:    30,
		PinnedMemoryChars:    settings.DefaultPinnedMemoryChars,
		CodeTimeoutSeconds:   120,
		TelegramAllowedUsers: "",
		SafetyGuardEnabled:   true,
	}

	if h.settingsStore != nil {
		st = h.settingsStore.Get()
	} else if h.env != nil {
		voice := settings.TranscriptionDefaults(h.env)
		st.STTEnabled, st.STTModel = voice.STTEnabled, voice.STTModel
		st.STTBaseURL, st.STTAPIKey = voice.STTBaseURL, voice.STTAPIKey
		if h.env.AgentDefaultLanguage != "" {
			st.DefaultLanguage = h.env.AgentDefaultLanguage
		}
		if h.env.RouterBaseURL != "" {
			st.RouterBaseURL = h.env.RouterBaseURL
		}
		if h.env.RouterAPIKey != "" {
			st.RouterAPIKey = h.env.RouterAPIKey
		}
		if h.env.RouterModel != "" {
			st.RouterModel = h.env.RouterModel
		}
		if h.env.AgentContextWindow > 0 {
			st.ContextWindow = h.env.AgentContextWindow
		}
		if h.env.AgentCompactRatio > 0 {
			st.CompactRatio = h.env.AgentCompactRatio
		}
		if h.env.AgentMaxHistoryTurns > 0 {
			st.MaxHistoryTurns = h.env.AgentMaxHistoryTurns
		}
		if h.env.AgentAutoCompressTokens > 0 {
			st.AutoCompressTokens = h.env.AgentAutoCompressTokens
		}
		if h.env.AgentMaxToolIterations > 0 {
			st.MaxToolIterations = h.env.AgentMaxToolIterations
		}
		if h.env.AgentCodeTimeoutSeconds > 0 {
			st.CodeTimeoutSeconds = h.env.AgentCodeTimeoutSeconds
		}
		if h.env.TelegramAllowedUsers != "" {
			st.TelegramAllowedUsers = h.env.TelegramAllowedUsers
		}
	}

	renderTempl(c, http.StatusOK, templates.SettingsPage(st, ""))
}

func (h *WebHandler) SettingsModels(c *gin.Context) {
	models, err := h.agent.ListAvailableModels(c.Request.Context())
	if err != nil {
		h.logger.Warn("failed to fetch models", map[string]any{"error": err.Error()})
	}
	renderTempl(c, http.StatusOK, templates.ModelCatalog(models, err != nil))
}

func (h *WebHandler) SettingsSave(c *gin.Context) {
	if h.settingsStore == nil {
		c.String(http.StatusInternalServerError, "Settings store not initialized")
		return
	}

	st := h.settingsStore.Get()
	if value, provided := c.GetPostForm("pinned_memory_chars"); provided {
		limit, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || limit <= 0 {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Enter a positive character limit for pinned memory.", "برای سقف نویسه‌های حافظهٔ سنجاق‌شده عددی مثبت وارد کنید."))
			return
		}
		st.PinnedMemoryChars = limit
	}

	st.DefaultLanguage = c.DefaultPostForm("default_language", "en")
	oldURL := st.RouterBaseURL
	st.RouterBaseURL = strings.TrimSpace(c.PostForm("router_base_url"))
	if key := strings.TrimSpace(c.PostForm("router_api_key")); key != "" {
		st.RouterAPIKey = key
	} else if st.RouterBaseURL != oldURL {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Enter the key for the new router URL.", "کلید اتصال به روتر جدید را وارد کنید."))
		return
	}

	selectedModel := strings.TrimSpace(c.PostForm("router_model"))
	customModel := strings.TrimSpace(c.PostForm("custom_router_model"))
	if selectedModel == "__custom__" && customModel != "" {
		st.RouterModel = customModel
	} else if selectedModel != "" && selectedModel != "__custom__" {
		st.RouterModel = selectedModel
	} else if customModel != "" {
		st.RouterModel = customModel
	}

	if value, provided := c.GetPostForm("stt_enabled"); provided {
		st.STTEnabled = value == "true"
		st.STTModel = strings.TrimSpace(c.PostForm("stt_model"))
		oldURL := strings.TrimRight(strings.TrimSpace(st.STTBaseURL), "/")
		st.STTBaseURL = strings.TrimRight(strings.TrimSpace(c.PostForm("stt_base_url")), "/")
		if st.STTBaseURL == "" || st.STTBaseURL != oldURL || c.PostForm("clear_stt_api_key") == "true" {
			st.STTAPIKey = ""
		}
		if key := strings.TrimSpace(c.PostForm("stt_api_key")); st.STTBaseURL != "" && key != "" {
			st.STTAPIKey = key
		}
		if err := st.ValidateTranscription(); err != nil {
			message := templates.T(c.Request.Context(), "Enter a valid speech-to-text API base URL.", "آدرس پایهٔ معتبر برای API تبدیل گفتار به متن وارد کنید.")
			if errors.Is(err, settings.ErrTranscriptionModel) {
				message = templates.T(c.Request.Context(), "Enter the speech-to-text model ID for this provider.", "شناسهٔ مدل تبدیل گفتار به متن این ارائه‌دهنده را وارد کنید.")
			}
			c.String(http.StatusBadRequest, message)
			return
		}
	}

	st.TelegramAllowedUsers = strings.TrimSpace(c.PostForm("telegram_allowed_users"))
	if st.TelegramAllowedUsers != "" {
		if _, err := settings.TelegramSenderIDs(strings.Split(st.TelegramAllowedUsers, ",")); err != nil {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Enter numeric Telegram user IDs separated by commas.", "شناسهٔ عددی حساب تلگرام را وارد کنید. چند شناسه را با کامای انگلیسی جدا کنید."))
			return
		}
	}
	st.SafetyGuardEnabled = c.PostForm("safety_guard_enabled") == "true"

	if n, err := strconv.Atoi(c.PostForm("context_window")); err == nil && n > 0 {
		st.ContextWindow = n
	}
	if f, err := strconv.ParseFloat(c.PostForm("compact_ratio"), 64); err == nil && f > 0 {
		st.CompactRatio = f
	}
	if n, err := strconv.Atoi(c.PostForm("auto_compress_tokens")); err == nil && n > 0 {
		st.AutoCompressTokens = n
	}
	if n, err := strconv.Atoi(c.PostForm("max_history_turns")); err == nil && n > 0 {
		st.MaxHistoryTurns = n
	}
	if n, err := strconv.Atoi(c.PostForm("max_tool_iterations")); err == nil && n > 0 {
		st.MaxToolIterations = n
	}
	if n, err := strconv.Atoi(c.PostForm("code_timeout_seconds")); err == nil && n > 0 {
		st.CodeTimeoutSeconds = n
	}

	for _, key := range []string{"schedule_idle_seconds", "schedule_model_seconds", "schedule_script_seconds"} {
		if value, provided := c.GetPostForm(key); provided {
			if err := st.ScheduleTimeouts.Set(key, value); err != nil {
				c.String(http.StatusBadRequest, templates.T(c.Request.Context(), "Invalid scheduled task timeout.", "مهلت اجرای کار زمان‌بندی‌شده نامعتبر است."))
				return
			}
		}
	}

	if err := h.settingsStore.Update(c.Request.Context(), st); err != nil {
		if errors.Is(err, settings.ErrPinnedMemoryInUse) {
			c.String(http.StatusConflict, templates.T(c.Request.Context(), "The new limit is below your current pinned memory usage. Shorten or unpin facts first.", "سقف جدید از حجم فعلی حافظهٔ سنجاق‌شده کمتر است. ابتدا چند نکته را کوتاه کنید یا از سنجاق خارج کنید."))
			return
		}

		h.logger.Error("failed to update settings", map[string]any{"error": err.Error()})
		c.String(http.StatusInternalServerError, "Error saving settings: "+err.Error())
		return
	}

	// Update active cookie to match saved language
	c.SetCookie(middleware.CookieName(c, "agent_lang"), st.DefaultLanguage, 3600*24*365, "/", "", false, false)

	// Also sync safety manager if present
	if h.safetyMgr != nil {
		h.safetyMgr.SetEnabled(st.SafetyGuardEnabled)
	}

	msg := templates.T(c.Request.Context(), "System settings saved and applied successfully!", "تنظیمات سیستم با موفقیت در دیتابیس ذخیره و بلافاصله اعمال شد!")
	renderTempl(c, http.StatusOK, templates.SettingsPage(st, msg))
}

// isAuthenticated verifies if current request has a valid session token
func (h *WebHandler) isAuthenticated(c *gin.Context) bool {
	if h.authService == nil || h.cache == nil || h.env == nil {
		return true
	}
	ctx := c.Request.Context()
	jwtSecret := h.env.JWTSecret

	if accessToken, err := c.Cookie(middleware.CookieName(c, middleware.AccessTokenCookie)); err == nil && accessToken != "" {
		if claims, err := jwtutil.ValidateAccessToken(jwtSecret, accessToken); err == nil {
			if session, err := h.cache.GetSession(ctx, claims.Subject); err == nil && session != nil && session.IsActive {
				if subtle.ConstantTimeCompare([]byte(session.Token), []byte(accessToken)) == 1 {
					return true
				}
			} else if h.userManager != nil && h.roleManager != nil {
				// Cache missed (server restarted) - recover session from persistent user database
				if user, err := h.userManager.GetByID(ctx, claims.Subject); err == nil && user != nil && user.IsActive {
					if recovered, err := middleware.NewSession(user.Username, user.Roles, h.roleManager.GetPermissionsForRoles(user.Roles), claims.Subject, jwtSecret); err == nil {
						_ = h.cache.SetSession(ctx, claims.Subject, recovered, jwtutil.RefreshTokenTTL)
						return true
					}
				}
			}
		}
	}
	return false
}

// WebAuthMiddleware protects web routes with cookie authentication
func (h *WebHandler) WebAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.authService == nil || h.cache == nil || h.env == nil {
			c.Next()
			return
		}

		path := c.Request.URL.Path
		if path == "/login" || strings.HasPrefix(path, "/static/") || path == "/favicon.ico" {
			c.Next()
			return
		}

		ctx := c.Request.Context()
		jwtSecret := h.env.JWTSecret

		// 1. Try access token
		if accessToken, err := c.Cookie(middleware.CookieName(c, middleware.AccessTokenCookie)); err == nil && accessToken != "" {
			if claims, err := jwtutil.ValidateAccessToken(jwtSecret, accessToken); err == nil {
				if session, err := h.cache.GetSession(ctx, claims.Subject); err == nil && session != nil && session.IsActive {
					if subtle.ConstantTimeCompare([]byte(session.Token), []byte(accessToken)) == 1 {
						c.Set("web_roles", session.Roles)
						c.Next()
						return
					}
				} else if h.userManager != nil && h.roleManager != nil {
					// Cache missed (server restarted) - recover session from persistent user database
					if user, err := h.userManager.GetByID(ctx, claims.Subject); err == nil && user != nil && user.IsActive {
						if recovered, err := middleware.NewSession(user.Username, user.Roles, h.roleManager.GetPermissionsForRoles(user.Roles), claims.Subject, jwtSecret); err == nil {
							_ = h.cache.SetSession(ctx, claims.Subject, recovered, jwtutil.RefreshTokenTTL)
							middleware.SetTokenCookies(c, recovered.Token, recovered.RefreshToken)
							c.Set("web_roles", recovered.Roles)
							c.Next()
							return
						}
					}
				}
			}
		}

		// 2. Try refresh token
		if refreshToken, err := c.Cookie(middleware.CookieName(c, middleware.RefreshTokenCookie)); err == nil && refreshToken != "" {
			if claims, err := jwtutil.ValidateRefreshToken(jwtSecret, refreshToken); err == nil {
				userID := claims.Subject
				session, sErr := h.cache.GetSession(ctx, userID)
				if (sErr == nil && session != nil && session.IsActive && subtle.ConstantTimeCompare([]byte(session.RefreshToken), []byte(refreshToken)) == 1) || session == nil {
					if h.userManager != nil && h.roleManager != nil {
						user, err := h.userManager.GetByID(ctx, userID)
						if err == nil && user != nil && user.IsActive {
							newSession, err := middleware.NewSession(user.Username, user.Roles, h.roleManager.GetPermissionsForRoles(user.Roles), userID, jwtSecret)
							if err == nil {
								_ = h.cache.SetSession(ctx, userID, newSession, jwtutil.RefreshTokenTTL)
								middleware.SetTokenCookies(c, newSession.Token, newSession.RefreshToken)
								c.Set("web_roles", newSession.Roles)
								c.Next()
								return
							}
						}
					}
				}
			}
		}

		// Unauthorized: clear cookies and redirect to login
		middleware.ClearTokenCookies(c)
		if c.GetHeader("HX-Request") == "true" {
			c.Header("HX-Redirect", "/login")
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Redirect(http.StatusSeeOther, "/login")
		c.Abort()
	}
}

// EnsureRouterConfigured redirects users to /settings if LLM credentials are not configured
func (h *WebHandler) EnsureRouterConfigured() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		// Backups and provider setup must work before model credentials are available.
		if path == "/settings" || strings.HasPrefix(path, "/settings/") ||
			path == "/backup" || strings.HasPrefix(path, "/backup/") || path == "/heartbeat" ||
			path == "/login" || path == "/logout" || strings.HasPrefix(path, "/static/") {
			c.Next()
			return
		}

		configured := true
		if h.settingsStore != nil {
			st := h.settingsStore.Get()
			if strings.TrimSpace(st.RouterBaseURL) == "" || strings.TrimSpace(st.RouterAPIKey) == "" {
				configured = false
			}
		} else if h.env != nil {
			if strings.TrimSpace(h.env.RouterBaseURL) == "" || strings.TrimSpace(h.env.RouterAPIKey) == "" {
				configured = false
			}
		}

		if !configured {
			if c.GetHeader("HX-Request") == "true" {
				c.Header("HX-Redirect", "/settings")
				c.AbortWithStatus(http.StatusOK)
				return
			}
			c.Redirect(http.StatusSeeOther, "/settings")
			c.Abort()
			return
		}

		c.Next()
	}
}

func (h *WebHandler) LoginPage(c *gin.Context) {
	if h.isAuthenticated(c) {
		c.Redirect(http.StatusSeeOther, "/")
		return
	}
	h.renderLogin(c, http.StatusOK, "", "")
}

func (h *WebHandler) renderLogin(c *gin.Context, status int, message, username string) {
	c.Header("Cache-Control", "no-store")
	var challenge *types.CaptchaResponse
	if h.captcha != nil && h.captcha.Enabled() {
		var apiErr *types.APIError
		challenge, apiErr = h.captcha.New(c.Request.Context())
		if apiErr != nil {
			status = http.StatusServiceUnavailable
			message = templates.T(c.Request.Context(), "Verification is temporarily unavailable. Reload to try again.", "کد امنیتی موقتاً در دسترس نیست. صفحه را دوباره بارگذاری کنید.")
		}
	}
	renderTempl(c, status, templates.LoginPage(message, username, challenge, status == http.StatusServiceUnavailable))
}

func (h *WebHandler) LoginPost(c *gin.Context) {
	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")

	if username == "" || password == "" {
		h.renderLogin(c, http.StatusBadRequest, templates.T(c.Request.Context(), "Please provide both username and password.", "لطفاً نام کاربری و رمز عبور را وارد کنید."), username)
		return
	}

	if h.authService == nil {
		c.Redirect(http.StatusSeeOther, "/")
		return
	}

	req := types.LoginRequest{
		Username:      username,
		Password:      password,
		CaptchaID:     c.PostForm("captcha_id"),
		CaptchaAnswer: c.PostForm("captcha_answer"),
	}

	user, session, apiErr := h.authService.Login(c.Request.Context(), req)
	if apiErr != nil {
		msg := templates.T(c.Request.Context(), "Invalid credentials. Please try again.", "نام کاربری یا رمز عبور اشتباه است.")
		switch apiErr.Code {
		case types.CodeInvalidCaptcha:
			msg = templates.T(c.Request.Context(), "The verification code is incorrect or expired. Try the new code.", "کد امنیتی نادرست یا منقضی شده است. کد جدید را وارد کنید.")
		case types.CodeTooManyRequests:
			msg = templates.T(c.Request.Context(), "Too many sign-in attempts. Try again later.", "تعداد تلاش‌های ورود زیاد است. کمی بعد دوباره تلاش کنید.")
		}
		h.renderLogin(c, apiErr.HTTPStatus, msg, username)
		return
	}

	middleware.SetTokenCookies(c, session.Token, session.RefreshToken)
	h.logger.Info("panel user logged in", map[string]any{"username": user.Username})
	c.Redirect(http.StatusSeeOther, "/")
}

func (h *WebHandler) LogoutGet(c *gin.Context) {
	if h.authService != nil {
		for _, name := range []string{middleware.AccessTokenCookie, middleware.RefreshTokenCookie} {
			if tok, err := c.Cookie(middleware.CookieName(c, name)); err == nil && tok != "" {
				h.authService.Logout(c.Request.Context(), tok)
				break
			}
		}
	}
	middleware.ClearTokenCookies(c)
	c.Redirect(http.StatusSeeOther, "/login")
}
