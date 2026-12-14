package handlers

import "github.com/onionj/lili-agent/internal/locale"

import (
	"bytes"
	"context"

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
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/release"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/onionj/lili-agent/internal/types"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/web"
	"github.com/onionj/lili-agent/web/templates"
)

// WebHandler serves the HTMX + templ dashboard and web interface
type WebHandler struct {
	lifetime         context.Context
	browser          *browser.Client
	embeddingService *embedding.Service
	releases         *release.Checker
	liveTurns        sync.Map // session ID to active *chatLiveTurn
	agent            *agent.Agent
	schedulerMgr     *scheduler.Manager
	safetyMgr        *safety.Manager
	settingsStore    *settings.Store
	env              *envs.Env
	logger           *logger.Logger
	authService      *services.AuthService
	captcha          *services.CaptchaService
	userManager      *database.UserManager
	roleManager      *database.RoleManager
	cache            *database.CacheManager
}

// NewWebHandler creates a new WebHandler
func NewWebHandler(ag *agent.Agent, sched *scheduler.Manager, sm *safety.Manager, st *settings.Store, env *envs.Env, log *logger.Logger) *WebHandler {
	if sm != nil && ag != nil && ag.GetSessionStore() != nil {
		sm.OnWebChange(func(session string) { ag.GetSessionStore().Updates.Publish(session, false) })
	}
	return &WebHandler{
		lifetime:      context.Background(),
		releases:      release.NewChecker(),
		agent:         ag,
		schedulerMgr:  sched,
		safetyMgr:     sm,
		settingsStore: st,
		env:           env,
		logger:        log,
	}
}

// SetLifetime scopes work that must outlast the web request to the server process.
func (h *WebHandler) SetLifetime(ctx context.Context) {
	h.lifetime = ctx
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
	h.registerViewerRoutes(r)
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
		mainGroup.GET("/chat/history", h.ChatOlderHistory)
		mainGroup.GET("/chat/sessions", h.ChatSidebar)
		mainGroup.GET("/panel/updates", h.PanelUpdates)
		mainGroup.GET("/chat/sync", h.ChatSync)
		mainGroup.GET("/chat/live", h.chatLive)
		mainGroup.GET("/chat/file", h.ChatDownloadFile)

		// Prompt & Soul
		mainGroup.GET("/prompt", h.PromptPage)
		mainGroup.GET("/prompt/sessions", h.PromptSessions)
		mainGroup.PUT("/prompt/save", h.PromptSave)
		mainGroup.POST("/prompt/preview", h.PromptPreview)

		// Tools & Memories
		mainGroup.GET("/tools", h.ToolsPage)
		mainGroup.GET("/skills", h.SkillsPage)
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
		mainGroup.POST("/schedules/:id/toolsets", h.requirePanelAdmin, h.ScheduleToolsets)
		mainGroup.POST("/schedules/:id/notifications", h.ScheduleNotifications)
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
		mainGroup.GET("/settings/account", h.PanelAccount)
		mainGroup.POST("/settings/account", h.PanelAccount)
		mainGroup.GET("/settings/release", func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			renderTempl(c, http.StatusOK, templates.ReleaseStatus(release.Current(), h.releases.Latest()))
		})
		mainGroup.POST("/settings/save", h.SettingsSave)
		mainGroup.GET("/settings/browser", h.requirePanelAdmin, h.browserSettingsPage)
		mainGroup.POST("/settings/browser", h.browserSettingsSave)
		mainGroup.GET("/settings/browser/sessions", h.browserSessions)
		mainGroup.POST("/settings/browser/storage", h.browserSessions)
		mainGroup.POST("/settings/browser/profiles", h.browserSessions)
		mainGroup.GET("/settings/browser/profile-chats", h.browserProfileChats)
		mainGroup.POST("/settings/browser/terminate", h.browserSessions)
		mainGroup.GET("/settings/models", h.SettingsModels)
		mainGroup.POST("/settings/embedding/models", h.requirePanelAdmin, h.settingsEmbeddingModels)
		mainGroup.POST("/settings/embedding/test", h.requirePanelAdmin, h.settingsEmbeddingTest)
		mainGroup.GET("/settings/embedding/status", h.requirePanelAdmin, h.settingsEmbeddingStatus)
		mainGroup.GET("/settings/transcription/models", h.requirePanelAdmin, h.settingsTranscriptionModels)
		mainGroup.POST("/settings/transcription/test", h.requirePanelAdmin, h.settingsTranscriptionTest)
	}
}

func (h *WebHandler) ChatPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sessionID := c.DefaultQuery("session_id", "web-default")
	sidebar, extras, err := h.loadChatSidebar(c, sessionID)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	totalCount, _ := h.agent.GetSessionStore().GetHistoryCount(c.Request.Context(), sessionID)
	history, cursor, err := h.agent.GetSessionStore().ChatHistoryPage(c.Request.Context(), sessionID, "", "")
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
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
	renderTempl(c, http.StatusOK, templates.ChatPage(sessionID, sidebar, extras, history, cursor, totalCount, sidebarRevision(sidebar, extras), h.webUploadMiB(), h.agent.IsSessionRunning(sessionID), h.webSafetyRequests(c, sessionID), h.browser.Enabled() && webSafetyAdmin(c)))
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
			c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), locale.WebCouldNotDeleteTheConversation))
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
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebEnterATitleOf180Characters))
		return
	}
	if err := h.agent.GetSessionStore().SetSessionTitle(c.Request.Context(), sessionID, title); err != nil {
		c.String(http.StatusServiceUnavailable, templates.T(c.Request.Context(), locale.WebCouldNotSaveTheTitle))
		return
	}
	h.renderSessionTitle(c, title)
}

func (h *WebHandler) ChatSessionRenameAI(c *gin.Context) {
	sessionID := c.DefaultPostForm("session_id", "web-default")
	title, err := h.agent.GenerateSessionTitle(c.Request.Context(), sessionID)
	if err != nil {
		h.logger.Error("failed to generate session title with AI", map[string]any{"session_id": sessionID, "error": err.Error()})
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), locale.WebCouldNotGenerateATitle))
		return
	}
	h.renderSessionTitle(c, title)
}

func (h *WebHandler) renderSessionTitle(c *gin.Context, title string) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(html.EscapeString(title)))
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

func (h *WebHandler) ChatOlderHistory(c *gin.Context) {
	before := c.Query("before")
	if before == "" {
		c.Status(http.StatusBadRequest)
		return
	}
	c.Header("Cache-Control", "no-store")
	history, cursor, err := h.agent.GetSessionStore().ChatHistoryPage(c.Request.Context(), c.DefaultQuery("session_id", "web-default"), before, "")
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	var buf bytes.Buffer
	if err := templates.ChatHistoryItems(history).Render(c.Request.Context(), &buf); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.JSON(http.StatusOK, gin.H{"html": buf.String(), "cursor": cursor})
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
	running := h.agent.IsSessionRunning(sessionID)
	_, live := h.liveTurns.Load(sessionID)
	result := gin.H{"live": live, "total_count": total, "running": running}
	var safetyHTML bytes.Buffer
	if err := templates.ChatSafetyRequests(sessionID, h.webSafetyRequests(c, sessionID)).Render(ctx, &safetyHTML); err == nil {
		result["safety_html"] = safetyHTML.String()
		result["server_time_ms"] = time.Now().UnixMilli()
	}
	if c.Query("skip_sidebar") != "1" {
		page, extras, err := h.loadChatSidebar(c, sessionID)
		if err != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		revision := sidebarRevision(page, extras)
		result["sidebar_revision"] = revision
		if revision != c.Query("sidebar") {
			if err := writeSidebarPage(c, sessionID, result, page, extras); err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
		}
	}
	if !running && total != afterCount {
		history, cursor, err := store.ChatHistoryPage(ctx, sessionID, "", c.Query("from"))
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
		result["cursor"] = cursor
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

	in := transport.ParseInput(message, len(received) > 0)
	message = in.Text
	if in.Command.Name != "" || in.Hint {
		ctx := c.Request.Context()
		commands := transport.Commands{Agent: h.agent, Safety: h.safetyMgr, Logger: h.logger}
		request := transport.CommandRequest{
			SessionID: sessionID, Args: in.Args, Language: templates.GetLang(ctx), Help: locale.WebWelcome,
			CanManageSafety: webSafetyAdmin(c) && safetyDecisionOrigin.Check(c.Request) == nil, WaitForApproval: true,
		}
		var reply transport.CommandReply
		if in.Hint {
			reply = commands.Hint(request)
			reply.Role = llm.RoleAssistant
		} else {
			commandCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			stop := context.AfterFunc(h.lifetime, cancel)
			defer stop()
			defer cancel()
			if h.lifetime.Err() != nil {
				cancel()
			}
			reply = commands.Execute(commandCtx, in.Command, request)
		}
		component := templates.ChatMessageItem(reply.Role, reply.Text, nil)
		if isStream {
			c.Header("Content-Type", "text/event-stream")
			var buf bytes.Buffer
			_ = component.Render(ctx, &buf)
			b, _ := json.Marshal(buf.String())
			fmt.Fprintf(c.Writer, "event: done\ndata: %s\n\n", string(b))
			return
		}
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Writer.WriteString(`<div id="pending-thinking-bubble" hx-swap-oob="delete"></div>`)
		renderMultiple(c, http.StatusOK, component)
		return
	}

	// Web turns survive disconnect and a new submission interrupts an active turn.
	turnCtx := (transport.Turn{Destination: channel.Destination{Channel: channel.WebID}, Language: templates.GetLang(c.Request.Context()), Interrupt: true}).Context(h.lifetime)
	input := attachments.TurnInput{Files: received, Workspace: h.attachmentWorkspace()}
	if len(received) > 0 {
		input.Transcriber = h.transcriptionSettings().Transcriber()
	}
	chat := transport.Chat{Agent: h.agent, Safety: h.safetyMgr}
	if _, ok := middleware.GetAuthInfo(c); ok {
		turnCtx = tools.WithSharedSessions(turnCtx)
	}
	value, _ := c.Get("web_roles")
	roles, _ := value.([]string)
	if slices.Contains(roles, "admin") {
		if sameViewerOrigin(c.Request) {
			turnCtx = tools.WithBrowserAccess(turnCtx)
		}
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

		var viewerSession string
		if h.browser.Enabled() && webSafetyAdmin(c) {
			viewerSession = sessionID
		}
		var call agent.ToolExecutionRecord
		resp, err := chat.Run(turnCtx, sessionID, message, input, func(ev transport.ChatEvent) error {
			if ev.Type == agent.EventRetry || ev.Type == agent.EventRetryStarted {
				sendSSE(string(ev.Type), ev.Retry)
			}
			if ev.Type == agent.EventToolCall || ev.Type == agent.EventToolResult {
				complete := ev.Type == agent.EventToolResult
				if complete {
					call.Result = ev.ToolResult
				} else {
					call = agent.ToolExecutionRecord{Name: ev.ToolName, Arguments: ev.ToolArgs}
				}
				var buf bytes.Buffer
				if err := templates.LiveToolCall(call, complete, viewerSession).Render(viewCtx, &buf); err == nil {
					sendSSE("steps", gin.H{"html": buf.String(), "complete": complete})
				}
			}
			if board := ev.Output.Board; board != nil {
				var buf bytes.Buffer
				if err := templates.WhiteboardBlock(board).Render(viewCtx, &buf); err == nil {
					sendSSE("whiteboard", buf.String())
				}
			}
			return nil
		})

		if err != nil {
			h.logger.Error("web chat stream error", map[string]any{"error": err.Error()})
			reply := templates.T(c.Request.Context(), locale.WebProcessingError) + err.Error()
			sendSSE("done", gin.H{"error": reply})
			return
		}

		var buf bytes.Buffer
		_ = templates.ChatMessageItem("assistant", resp.Content, resp.ToolCalls).Render(viewCtx, &buf)
		totalCount, _ := h.agent.GetSessionStore().GetHistoryCount(context.Background(), sessionID)
		sendSSE("done", gin.H{"html": buf.String(), "total_count": totalCount})
		h.agent.CompleteBackgroundReview(turnCtx, resp)
		return
	}

	resp, err := chat.Run(turnCtx, sessionID, message, input, nil)
	if err != nil {
		h.logger.Error("web chat error", map[string]any{"error": err.Error()})
		reply := templates.T(c.Request.Context(), locale.WebProcessingError) + err.Error()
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

func (h *WebHandler) getLang(c *gin.Context) string {
	if l, ok := c.Request.Context().Value(templates.LangKey).(string); ok && l != "" {
		return l
	}
	if h.settingsStore != nil {
		return locale.Normalize(h.settingsStore.Get().DefaultLanguage)
	}
	if h.env != nil && h.env.AgentDefaultLanguage != "" {
		return locale.Normalize(h.env.AgentDefaultLanguage)
	}
	if h.agent != nil && h.agent.GetConfig().DefaultLanguage != "" {
		return h.agent.GetConfig().DefaultLanguage
	}
	return "en"
}

// LangMiddleware attaches the preferred language to request context
func (h *WebHandler) LangMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		lang := h.getLang(c)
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
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), locale.WebCouldNotClearTheConversation))
		return
	}
	renderTempl(c, http.StatusOK, templates.ChatClearedTranscript())
}

func (h *WebHandler) PromptPage(c *gin.Context) {
	store := h.agent.GetSessionStore()
	sessionID := strings.TrimSpace(c.Query("session_id"))
	if sessionID == "" {
		sessionID, _ = store.LatestActiveSession(c.Request.Context())
		if sessionID == "" {
			sessionID = "web-default"
		}
	}
	pm := h.agent.GetPromptManager()
	ctx := c.Request.Context()
	selected, err := store.SidebarSessionsByID(ctx, []string{sessionID})
	if err != nil {
		c.String(http.StatusInternalServerError, templates.T(ctx, locale.PanelDialogCouldNotCompleteTheAction))
		return
	}
	sessions, err := store.SidebarPage(ctx, "", "", false)
	if err != nil {
		c.String(http.StatusInternalServerError, templates.T(ctx, locale.PanelDialogCouldNotCompleteTheAction))
		return
	}
	inspection, err := h.agent.InspectSessionPrompt(agent.WithSessionLanguage(ctx, templates.GetLang(ctx)), sessionID, "")
	if err != nil {
		h.logger.Error("failed to inspect session prompt", map[string]any{"error": err})
		c.String(http.StatusInternalServerError, templates.T(ctx, locale.WebCouldNotInspectThePrompt))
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

	reviewPage, _ := strconv.Atoi(c.Query("review_page"))
	monitor, monitorErr := h.agent.ReviewMonitorPage(ctx, sessionID, reviewPage)
	renderTempl(c, http.StatusOK, templates.PromptPage(res, sessionID, selected, sessions, previewResp, monitor, monitorErr != nil))
}

func (h *WebHandler) PromptSessions(c *gin.Context) {
	ctx := c.Request.Context()
	params, _ := panelPage(c)
	before := c.Query("before")
	page, err := h.agent.GetSessionStore().SidebarPage(ctx, params.Query, before, false)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, agent.ErrInvalidSidebarCursor) {
			status = http.StatusBadRequest
		}
		c.String(status, templates.T(ctx, locale.PanelDialogCouldNotCompleteTheAction))
		return
	}
	if before != "" {
		renderTempl(c, http.StatusOK, templates.PromptSessionRows(c.Query("session_id"), params.Query, page))
		return
	}
	renderTempl(c, http.StatusOK, templates.PromptSessionResults(c.Query("session_id"), params.Query, page))
}

func (h *WebHandler) PromptSave(c *gin.Context) {
	content := c.PostForm("content")
	pm := h.agent.GetPromptManager()
	if err := pm.UpdateSoul(content); err != nil {
		c.String(http.StatusInternalServerError, `<span class="tag tag-danger">`+templates.T(c.Request.Context(), locale.WebErrorSavingPersona)+`</span>`)
		return
	}
	c.String(http.StatusOK, `<span class="tag tag-success">`+templates.T(c.Request.Context(), locale.WebPersonaSaved)+
		`</span><span id="soul-source" class="tag tag-accent" hx-swap-oob="outerHTML">`+html.EscapeString(pm.SoulSource())+`</span>`)
}

func (h *WebHandler) PromptPreview(c *gin.Context) {
	sessionID := c.DefaultPostForm("session_id", "web-default")
	message := c.PostForm("message")
	inspection, err := h.agent.InspectSessionPrompt(agent.WithSessionLanguage(c.Request.Context(), templates.GetLang(c.Request.Context())), sessionID, message)
	if err != nil {
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), locale.WebErrorPreviewingPrompt))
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
	page, _ := panelPage(c)
	manager := h.agent.GetMemoryManager()
	total, err := manager.Count(c.Request.Context(), page.Query)
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	offset := countPanelPage(&page, total)
	items, err := manager.Page(c.Request.Context(), page.Query, panelPageSize, offset)
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	c.Header("Vary", "HX-Target")
	if c.GetHeader("HX-Target") == "memory-results" {
		renderTempl(c, http.StatusOK, templates.MemoryResults(items, page))
		return
	}
	limit := settings.DefaultPinnedMemoryChars
	if h.settingsStore != nil {
		limit = h.settingsStore.Get().PinnedMemoryChars
	}
	renderTempl(c, http.StatusOK, templates.MemoriesPage(items, limit, page))
}

func (h *WebHandler) SkillsPage(c *gin.Context) {
	ctx := c.Request.Context()
	page, offset := panelPage(c)
	var skills []tools.SkillMatch
	var total int
	tool, _ := h.agent.GetToolsRegistry().Get("file_ops")
	if files, ok := tool.(*tools.FileOpsTool); ok {
		var err error
		skills, total, err = files.SkillPage(ctx, page.Query, panelPageSize, offset)
		if err != nil {
			h.logger.Warn("failed to list skills", map[string]any{"error": err.Error()})
			c.String(http.StatusInternalServerError, templates.T(ctx, locale.SkillsLoadFailed))
			return
		}
	}
	countPanelPage(&page, total)
	c.Header("Vary", "HX-Target")
	if c.GetHeader("HX-Target") == "skill-results" {
		renderTempl(c, http.StatusOK, templates.SkillResults(skills, page))
		return
	}
	renderTempl(c, http.StatusOK, templates.SkillsPage(skills, page))
}

func writeMemoryError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	switch {
	case errors.Is(err, tools.ErrInvalidFact):
		c.String(http.StatusBadRequest, templates.T(ctx, locale.WebEnterAFactOf1180Characters))
	case errors.Is(err, tools.ErrPinLimit):
		c.String(http.StatusConflict, templates.T(ctx, locale.WebPinnedFactsExceedTheCharacterLimitSetIn))
	case errors.Is(err, sql.ErrNoRows):
		c.String(http.StatusNotFound, templates.T(ctx, locale.WebMemoryNotFound))
	default:
		c.String(http.StatusInternalServerError, templates.T(ctx, locale.WebCouldNotSaveTheMemory))
	}
}

func (h *WebHandler) MemoryAdd(c *gin.Context) {
	_, err := h.agent.GetMemoryManager().SaveNew(c.Request.Context(), c.PostForm("content"))
	if err != nil {
		writeMemoryError(c, err)
		return
	}
	c.Header("HX-Trigger", "memoriesChanged")
	c.Status(http.StatusOK)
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
	c.Header("HX-Trigger-After-Swap", "memoryPageChanged")
	renderTempl(c, http.StatusOK, templates.MemoryCard(item))
}

func (h *WebHandler) MemoryDelete(c *gin.Context) {
	id := c.Param("id")
	if err := h.agent.GetMemoryManager().Delete(c.Request.Context(), id); err != nil {
		writeMemoryError(c, err)
		return
	}
	c.Header("HX-Trigger", "memoryPageChanged")
	c.Status(http.StatusOK)
}

func (h *WebHandler) MemoryClearAll(c *gin.Context) {
	if err := h.agent.GetMemoryManager().ClearAll(c.Request.Context()); err != nil {
		writeMemoryError(c, err)
		return
	}
	c.Redirect(http.StatusSeeOther, "/memories")
}

func (h *WebHandler) SchedulesPage(c *gin.Context) {
	page, offset := panelPage(c)
	var jobs []scheduler.Job
	if h.schedulerMgr != nil {
		var err error
		jobs, err = h.schedulerMgr.Page(c.Request.Context(), panelPageSize+1, offset)
		if err != nil {
			h.logger.Error("failed to list schedules", map[string]any{"error": err.Error()})
		}
	}
	jobs = trimPanelPage(jobs, &page)
	c.Header("Vary", "HX-Target")
	if c.GetHeader("HX-Target") == "schedule-list" {
		renderTempl(c, http.StatusOK, templates.ScheduleList(jobs, page))
		return
	}
	renderTempl(c, http.StatusOK, templates.SchedulesPage(jobs, page))
}

func (h *WebHandler) ScheduleAdd(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.String(http.StatusInternalServerError, "Scheduler not initialized")
		return
	}

	taskPrompt := strings.TrimSpace(c.PostForm("task_prompt"))
	name := c.PostForm("name")
	schedType := c.DefaultPostForm("type", "cron")
	cronExpr := strings.TrimSpace(c.PostForm("cron_expr"))
	runAtStr := strings.TrimSpace(c.PostForm("run_at"))
	sessionID := strings.TrimSpace(c.DefaultPostForm("session_id", "web-default"))

	if taskPrompt == "" {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleEmpty))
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
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleTimeInvalid)+err.Error())
			return
		}
		job, err = h.schedulerMgr.Create(c.Request.Context(), scheduler.Job{SessionID: sessionID, Name: name, TaskPrompt: taskPrompt, Mode: scheduler.ModeReminder, RunAt: &runAt})
	} else {
		switch schedType {
		case "daily":
			zone := c.PostForm("timezone")
			clock, parseErr := time.Parse("15:04", c.PostForm("daily_time"))
			_, zoneErr := time.LoadLocation(zone)
			if zone == "" || zone == "Local" || parseErr != nil || zoneErr != nil {
				c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleInvalidDaily))
				return
			}
			cronExpr = fmt.Sprintf("CRON_TZ=%s %d %d * * *", zone, clock.Minute(), clock.Hour())
		case "cron":
			if cronExpr == "" {
				cronExpr = "*/30 * * * *"
			}
		default:
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleInvalidDaily))
			return
		}
		policy := c.PostForm("notify_on_change")
		if policy != "" && policy != "true" && policy != "false" {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleInvalidPolicy))
			return
		}
		sets, valid := scheduleFormToolsets(c, false)
		if !valid {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleToolsetsInvalid))
			return
		}
		job, err = h.schedulerMgr.Create(c.Request.Context(), scheduler.Job{
			EnabledToolsets: sets, SessionID: sessionID, Name: name, TaskPrompt: taskPrompt, Mode: scheduler.ModeTask, CronExpr: cronExpr,
			AllowBrowserProfile: webSafetyAdmin(c), ContextMode: scheduler.ContextMode(c.PostForm("context_mode")), NotifyOnChange: policy == "true",
		})
	}

	if err != nil {
		h.logger.Error("failed to create schedule", map[string]any{"error": err.Error()})
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleFailed)+err.Error())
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
		c.String(http.StatusInternalServerError, templates.T(c.Request.Context(), locale.ScheduleStatusFailed)+err.Error())
		return
	}
	h.renderScheduleRow(c, id)
}

func scheduleFormToolsets(c *gin.Context, editing bool) (scheduler.Toolsets, bool) {
	switch c.PostForm("toolset_mode") {
	case "selected":
		return append(scheduler.Toolsets{}, c.PostFormArray("toolsets")...), true
	case "inherit":
		return nil, true
	case "":
		return nil, !editing
	default:
		return nil, false
	}
}

func (h *WebHandler) ScheduleToolsets(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	sets, valid := scheduleFormToolsets(c, true)
	if !valid || h.schedulerMgr.UpdateToolsets(c.Request.Context(), c.Param("id"), "", sets) != nil {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleToolsetsInvalid))
		return
	}
	h.renderScheduleRow(c, c.Param("id"))
}

func (h *WebHandler) ScheduleNotifications(c *gin.Context) {
	if h.schedulerMgr == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	id := c.Param("id")
	policy := c.PostForm("notify_on_change")
	if (policy != "true" && policy != "false") || h.schedulerMgr.UpdateNotifications(c.Request.Context(), id, "", policy == "true") != nil {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.ScheduleInvalidPolicy))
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
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebCouldNotSaveScheduleContext))
		return
	}
	h.renderScheduleRow(c, id)
}

func (h *WebHandler) renderScheduleRow(c *gin.Context, id string) {
	jobs, err := h.schedulerMgr.Find(c.Request.Context(), "", id, "")
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	if len(jobs) > 0 {
		renderTempl(c, http.StatusOK, templates.ScheduleRow(jobs[0]))
		return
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
	page, offset := panelPage(c)
	tracker := h.agent.GetTokenTracker()
	var summary agent.TokenStatsSummary
	var logs []agent.TokenLogEntry
	if tracker != nil {
		var err error
		summary, err = tracker.GetSummary(c.Request.Context())
		if err != nil {
			h.logger.Warn("failed to get token summary", map[string]any{"error": err.Error()})
		}
		logs, err = tracker.LogPage(c.Request.Context(), panelPageSize+1, offset)
		if err != nil {
			h.logger.Warn("failed to list token logs", map[string]any{"error": err.Error()})
		}
	}
	logs = trimPanelPage(logs, &page)
	renderTempl(c, http.StatusOK, templates.TokensPage(summary, logs, page))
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
	msg := templates.T(c.Request.Context(), locale.WebRestoreQueuedForTheNextServiceRestartThe)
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
		MaxToolIterations:    h.env.ToolIterationLimit(),
		PinnedMemoryChars:    settings.DefaultPinnedMemoryChars,
		CodeTimeoutSeconds:   120,
		TelegramAllowedUsers: "",
		SafetyGuardEnabled:   true,
	}

	if h.settingsStore != nil {
		st = h.settingsStore.Get()
	} else if h.env != nil {
		st.ApplyEmbeddingDefaults(h.env)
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
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebEnterAPositiveCharacterLimitForPinnedMemory))
			return
		}
		st.PinnedMemoryChars = limit
	}

	previousDefault := st.DefaultLanguage
	st.DefaultLanguage = locale.Normalize(c.DefaultPostForm("default_language", previousDefault))
	oldURL := st.RouterBaseURL
	st.RouterBaseURL = strings.TrimSpace(c.PostForm("router_base_url"))
	if key := strings.TrimSpace(c.PostForm("router_api_key")); key != "" {
		st.RouterAPIKey = key
	} else if st.RouterBaseURL != oldURL {
		c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebEnterTheKeyForTheNewRouterUrl))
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

	if value, provided := c.GetPostForm("vector_backend"); provided {
		st.VectorBackend = value
	}
	applyEmbeddingForm(c, &st)
	if c.PostForm("embedding_sources_present") == "true" {
		st.EmbeddingSkills = c.PostForm("embedding_skills") == "true"
		st.EmbeddingHistory = c.PostForm("embedding_history") == "true"
	}
	if value, provided := c.GetPostForm("embedding_enabled"); provided {
		st.EmbeddingEnabled = value == "true"
		st.EmbeddingModel = strings.TrimSpace(c.PostForm("embedding_model"))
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
			message := templates.T(c.Request.Context(), locale.WebEnterAValidSpeechToTextApiBase)
			if errors.Is(err, settings.ErrTranscriptionModel) {
				message = templates.T(c.Request.Context(), locale.WebEnterTheSpeechToTextModelIdFor)
			}
			c.String(http.StatusBadRequest, message)
			return
		}
	}

	st.TelegramAllowedUsers = strings.TrimSpace(c.PostForm("telegram_allowed_users"))
	if st.TelegramAllowedUsers != "" {
		if _, err := settings.TelegramSenderIDs(strings.Split(st.TelegramAllowedUsers, ",")); err != nil {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebEnterNumericTelegramUserIdsSeparatedByCommas))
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
	if value, provided := c.GetPostForm("max_tool_iterations"); provided {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.SettingsMaxToolLoopIterationsPermittedPerSingleUser))
			return
		}
		st.MaxToolIterations = n
	}
	if n, err := strconv.Atoi(c.PostForm("code_timeout_seconds")); err == nil && n > 0 {
		st.CodeTimeoutSeconds = n
	}

	for _, key := range []string{"schedule_idle_seconds", "schedule_model_seconds", "schedule_script_seconds"} {
		if value, provided := c.GetPostForm(key); provided {
			if err := st.ScheduleTimeouts.Set(key, value); err != nil {
				c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebInvalidScheduledTaskTimeout))
				return
			}
		}
	}

	if err := h.settingsStore.Patch(c.Request.Context(), func(latest *settings.Settings) error {
		st.BrowserSettings = latest.BrowserSettings
		*latest = st
		return nil
	}); err != nil {
		if errors.Is(err, settings.ErrVectorBackend) {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.SettingsUnknownVectorBackend))
			return
		}
		if errors.Is(err, settings.ErrEmbeddingURL) {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.SettingsEmbeddingInvalidURL))
			return
		}
		if errors.Is(err, settings.ErrEmbeddingModel) {
			c.String(http.StatusBadRequest, templates.T(c.Request.Context(), locale.SettingsEmbeddingModelRequired))
			return
		}
		if errors.Is(err, settings.ErrPinnedMemoryInUse) {
			c.String(http.StatusConflict, templates.T(c.Request.Context(), locale.WebTheNewLimitIsBelowYourCurrentPinned))
			return
		}

		h.logger.Error("failed to update settings", map[string]any{"error": err.Error()})
		c.String(http.StatusInternalServerError, "Error saving settings: "+err.Error())
		return
	}

	if st.DefaultLanguage != previousDefault {
		ctx := context.WithValue(c.Request.Context(), templates.LangKey, st.DefaultLanguage)
		c.Request = c.Request.WithContext(context.WithValue(ctx, "lang", st.DefaultLanguage))
	}

	// Also sync safety manager if present
	if h.safetyMgr != nil {
		h.safetyMgr.SetEnabled(st.SafetyGuardEnabled)
	}

	msg := templates.T(c.Request.Context(), locale.WebSystemSettingsSavedAndAppliedSuccessfully)
	renderTempl(c, http.StatusOK, templates.SettingsPage(st, msg))
}

// isAuthenticated verifies if current request has a valid session token
func (h *WebHandler) isAuthenticated(c *gin.Context) bool {
	if h.authService == nil || h.cache == nil || h.env == nil {
		return true
	}
	return middleware.AuthenticateCookies(c, h.userManager, h.roleManager, h.cache, h.env.JWTSecret)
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

		if h.isAuthenticated(c) {
			// API and panel cookies share a format. Recheck the current role on
			// every panel request, including sessions issued before this policy.
			h.requirePanelAdmin(c)
			return
		}

		// A cross-site navigation can omit valid SameSite=Strict cookies. Retry
		// only known document routes from our own origin, without exposing data.
		external := c.Request.Method == http.MethodGet && c.GetHeader("Sec-Fetch-Site") == "cross-site"
		if external && c.GetHeader("Sec-Fetch-Dest") == "document" && (path == "/" || path == "/chat") {
			target := path
			if id := c.Query("session_id"); browser.ValidChatSession(id) {
				target += "?session_id=" + url.QueryEscape(id)
			}
			c.Header("Cache-Control", "private, no-store")
			renderTempl(c, http.StatusOK, templates.PanelEntry(target, templates.T(c.Request.Context(), locale.LayoutBackToChat)))
			c.Abort()
			return
		}
		if path == "/browser" && c.Request.Method == http.MethodGet && browser.ValidChatSession(c.Query("session_id")) {
			login := "/login?browser_session=" + url.QueryEscape(c.Query("session_id"))
			if external {
				renderTempl(c, http.StatusOK, templates.PanelEntry(login, templates.T(c.Request.Context(), locale.ViewerTitle)))
			} else {
				c.Redirect(http.StatusSeeOther, login)
			}
			c.Abort()
			return
		}
		if strings.HasPrefix(path, "/browser/") {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		// An unauthenticated response may arrive after a new login. Only
		// explicit sign-out and credential changes should clear the cookies.
		if path == "/settings/account" && c.Request.Method == http.MethodPost {
			h.renderLogin(c, http.StatusUnauthorized, templates.T(c.Request.Context(), locale.WebYourSignInIsNoLongerValidYour), "")
			c.Abort()
			return
		}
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
			path == "/backup" || strings.HasPrefix(path, "/backup/") || path == "/heartbeat" || path == "/panel/updates" ||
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
	if h.isAuthenticated(c) && (h.authService == nil || webSafetyAdmin(c)) {
		c.Redirect(http.StatusSeeOther, viewerReturn(c.Query("browser_session")))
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
			message = templates.T(c.Request.Context(), locale.WebVerificationIsTemporarilyUnavailableReloadToTryAgain)
		}
	}
	action := "/login"
	if id := c.Query("browser_session"); browser.ValidChatSession(id) {
		action += "?browser_session=" + url.QueryEscape(id)
	}
	renderTempl(c, status, templates.LoginPage(message, username, challenge, status == http.StatusServiceUnavailable, action))
}

func (h *WebHandler) LoginPost(c *gin.Context) {
	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")

	if username == "" || password == "" {
		h.renderLogin(c, http.StatusBadRequest, templates.T(c.Request.Context(), locale.WebPleaseProvideBothUsernameAndPassword), username)
		return
	}

	if h.authService == nil {
		c.Redirect(http.StatusSeeOther, viewerReturn(c.Query("browser_session")))
		return
	}

	req := types.LoginRequest{
		Username:      username,
		Password:      password,
		CaptchaID:     c.PostForm("captcha_id"),
		CaptchaAnswer: c.PostForm("captcha_answer"),
	}

	user, session, apiErr := h.authService.LoginPanel(c.Request.Context(), req)
	if apiErr != nil {
		msg := templates.T(c.Request.Context(), locale.WebInvalidCredentialsPleaseTryAgain)
		switch apiErr.Code {
		case types.CodeInvalidCaptcha:
			msg = templates.T(c.Request.Context(), locale.WebTheVerificationCodeIsIncorrectOrExpiredTry)
		case types.CodeTooManyRequests:
			msg = templates.T(c.Request.Context(), locale.WebTooManySignInAttemptsTryAgainLater)
		}
		h.renderLogin(c, apiErr.HTTPStatus, msg, username)
		return
	}

	middleware.SetTokenCookies(c, session.Token, session.RefreshToken)
	h.logger.Info("panel user logged in", map[string]any{"username": user.Username})
	c.Redirect(http.StatusSeeOther, viewerReturn(c.Query("browser_session")))
}

func (h *WebHandler) LogoutGet(c *gin.Context) {
	if h.authService != nil {
		for _, name := range []string{middleware.AccessTokenCookie, middleware.RefreshTokenCookie} {
			if tok, err := c.Cookie(middleware.CookieName(c, name)); err == nil && tok != "" {
				h.authService.Logout(c.Request.Context(), tok)
			}
		}
	}
	middleware.ClearTokenCookies(c)
	c.Redirect(http.StatusSeeOther, "/login")
}
