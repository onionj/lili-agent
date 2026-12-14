package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/docs"
	_ "github.com/onionj/lili-agent/docs"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/adapters/telegram"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/attachments"
	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/scheduler"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/transport"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/pkg/ratelimit"
	swagFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

// @title Lili Agent API
// @description Backend service and boilerplate for Lili Agent.
// @schemes https http
// @securityDefinitions.apikey CookieAuth
// @in cookie
// @name access_token
type Server struct {
	lifetime        context.Context
	cancelLifetime  context.CancelFunc
	browserClient   *browser.Client
	vectors         *embedding.Service
	router          *gin.Engine
	httpServer      *http.Server
	logger          *logger.Logger
	db              *database.DB
	cache           *database.CacheManager
	env             *envs.Env
	agent           *agent.Agent
	adapters        []transport.Adapter
	schedulerMgr    *scheduler.Manager
	schedulerRunner *scheduler.Runner
	safetyMgr       *safety.Manager
	settingsStore   *settings.Store
}

// New creates a new server instance
func New(env *envs.Env, db *database.DB, cache *database.CacheManager, logger *logger.Logger, runTests bool, extra ...transport.Factory) (*Server, error) {
	if env.AccessMode != "" && env.AccessMode != "isolated" && env.AccessMode != "host" {
		return nil, fmt.Errorf("LILI_ACCESS_MODE must be isolated or host")
	}
	gin.SetMode(gin.ReleaseMode)

	router := gin.New()

	if err := router.SetTrustedProxies(env.TrustedProxyList()); err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}

	// Initialize dynamic settings store
	settingsStore, err := settings.NewStore(db.SQL, env)
	if err != nil {
		return nil, fmt.Errorf("failed to init settings store: %w", err)
	}
	st := settingsStore.Get()

	// Initialize tools registry and sub-managers
	toolsReg := tools.NewRegistry()
	memMgr, err := tools.NewMemoryManager(db.SQL)
	if err != nil {
		return nil, fmt.Errorf("failed to init memory manager: %w", err)
	}

	sessionStore, err := agent.NewSessionStore(db.SQL)
	if err != nil {
		return nil, fmt.Errorf("failed to init session store: %w", err)
	}

	toolsReg.OnActivity = sessionStore.Updates.PublishActivity

	schedulerMgr := scheduler.NewManager(db.SQL)
	safetyMgr := safety.NewManager(st.SafetyGuardEnabled)

	codeTimeout := time.Duration(st.CodeTimeoutSeconds) * time.Second
	if codeTimeout <= 0 {
		codeTimeout = 120 * time.Second
	}
	toolsReg.Register(tools.NewCodeRunnerTool(env.WorkspaceDir, codeTimeout, safetyMgr))
	toolsReg.Register(tools.NewWebSearchTool())
	toolsReg.Register(tools.NewWebFetchTool())
	toolsReg.Register(tools.NewMemoryTool(memMgr))
	toolsReg.Register(tools.NewSessionHistoryTool(sessionStore))
	var files *tools.FileOpsTool
	if env.AccessMode == "host" {
		files = tools.NewHostFileOpsTool(env.WorkspaceDir, safetyMgr)
	} else {
		files = tools.NewFileOpsTool(env.WorkspaceDir)
	}
	if err := files.InstallLiliGuide(); err != nil {
		return nil, fmt.Errorf("install Lili guide: %w", err)
	}
	toolsReg.Register(files)
	scheduleTool := tools.NewScheduleTool(schedulerMgr)
	toolsReg.Register(scheduleTool)
	toolsReg.Register(tools.NewWhiteboardTool(env.WorkspaceDir))
	toolsReg.Register(tools.NewSendFileTool(env.WorkspaceDir))
	tokenTracker := agent.NewTokenTracker(db.SQL)
	vectors := embedding.NewService(db.SQL, env.DataDir, tokenTracker.EmbeddingObserver(logger))
	vectors.SkillDocuments = files.SkillDocuments
	files.SetVectorSearch(vectors)
	sessionStore.SetVectorSearch(vectors)
	memMgr.SetVectorSearch(vectors)
	settingsTool := tools.NewManageSettingsTool(settingsStore)
	settingsTool.SetEmbeddingStatus(vectors.Details)
	toolsReg.Register(settingsTool)

	promptMgr, err := prompt.NewDatabaseManager(db.SQL, env.SoulFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to load prompts: %w", err)
	}
	llmClient := llm.NewRouterClient(st.RouterBaseURL, st.RouterAPIKey, st.RouterModel, nil)
	agentConfig := func(st settings.Settings) agent.AgentConfig {
		limit := st.MaxToolIterations
		if limit == 0 {
			limit = agent.UnlimitedIterations
		}
		return agent.AgentConfig{
			DefaultLanguage:         st.DefaultLanguage,
			MaxHistoryTurns:         st.MaxHistoryTurns,
			AutoCompressTokens:      st.AutoCompressTokens,
			MaxIterations:           limit,
			PinnedMemoryRefreshIdle: env.AgentPinnedMemoryRefreshIdle,
		}
	}
	ag := agent.NewAgent(llmClient, toolsReg, promptMgr, memMgr, sessionStore, logger, agentConfig(st))

	ag.SetTokenTracker(tokenTracker)

	routes := channel.NewRegistry()
	browserClient := browser.NewRuntimeClient(env.HostURL, func() (string, string) {
		st := settingsStore.Get()
		if !st.BrowserEnabled {
			return "", ""
		}
		return st.BrowserURL, st.BrowserToken
	}, env.DataDir)
	browserClient.SetDefaultIdleMinutes(st.BrowserIdleMinutes)
	browserTool := tools.NewBrowserTool(browserClient, routes, func() string { return settingsStore.Get().DefaultLanguage }, env.WorkspaceDir)
	toolsReg.Register(browserTool)
	toolsReg.Register(tools.BrowserSessionsTool{Client: browserClient})
	rt := transport.Runtime{Env: env, Agent: ag, Settings: settingsStore, Safety: safetyMgr, Logger: logger}
	var adapters []transport.Adapter
	for _, open := range append([]transport.Factory{telegram.Open}, extra...) {
		adapter, err := open(rt)
		if err != nil {
			return nil, fmt.Errorf("open channel: %w", err)
		}
		if adapter == nil {
			continue
		}
		if err = routes.Register(adapter); err != nil {
			return nil, err
		}
		adapters = append(adapters, adapter)
	}
	// Listen for runtime settings updates
	settingsStore.OnChange(func(updated settings.Settings) {
		browserClient.SetDefaultIdleMinutes(updated.BrowserIdleMinutes)
		ag.UpdateConfig(agentConfig(updated))
		ag.UpdateLLMConfig(updated.RouterBaseURL, updated.RouterAPIKey, updated.RouterModel)
	})

	schedulerRunner := scheduler.NewRunner(
		schedulerMgr,
		logger,
		func(ctx context.Context, sessionID, taskPrompt string) (string, error) {
			if browserClient.Enabled() {
				var cleanup func()
				ctx, cleanup = browserTool.ScheduledContext(ctx, sessionID)
				defer cleanup()
			}
			resp, err := ag.ProcessScheduledTask(ctx, sessionID, taskPrompt)
			if err != nil {
				return "", err
			}
			return resp.Content, nil
		},
		func(ctx context.Context, tx *sql.Tx, sessionID, message string) error {
			return sessionStore.AddMessageTx(ctx, tx, sessionID, llm.Message{Role: llm.RoleAssistant, Content: message})
		},
		routes,
	)

	scheduleTool.SetRunner(schedulerRunner)
	schedulerRunner.OnDelivered(func(session string) { sessionStore.Updates.Publish(session, true) })
	schedulerRunner.SetLanguage(func() string { return ag.GetConfig().DefaultLanguage })
	schedulerRunner.SetTimeouts(func() scheduler.Timeouts {
		return settingsStore.Get().ScheduleTimeouts.Durations()
	})

	// Run scheduled scripts directly
	schedulerRunner.SetCodeRunner(func(ctx context.Context, lang, code string) (string, error) {
		payload, _ := json.Marshal(map[string]string{
			"language": lang,
			"code":     code,
		})
		res, err := toolsReg.Execute(ctx, "run_code", payload)
		if err != nil {
			return "", err
		}
		switch output := res.(type) {
		case tools.CodeExecutionResult:
			stdout := strings.TrimSpace(output.Stdout)
			stderr := strings.TrimSpace(output.Stderr)
			if !output.Success {
				details := output.ErrorMessage
				if stderr != "" {
					details += "\n" + stderr
				}
				return stdout, fmt.Errorf("%s", details)
			}
			if text := strings.TrimSpace(stdout + "\n" + stderr); text != "" {
				return text, nil
			}
			return locale.Text(ag.GetConfig().DefaultLanguage, locale.ScheduleCommandCompleted), nil
		case map[string]any:
			if output["status"] == "requires_user_approval" {
				return "", fmt.Errorf("code execution requires approval (request %v)", output["approval_request_id"])
			}
		}
		return "", fmt.Errorf("unexpected scheduled command result %T", res)
	})

	lifetime, cancelLifetime := context.WithCancel(context.Background())
	server := &Server{
		lifetime:        lifetime,
		cancelLifetime:  cancelLifetime,
		browserClient:   browserClient,
		vectors:         vectors,
		router:          router,
		logger:          logger,
		db:              db,
		cache:           cache,
		env:             env,
		agent:           ag,
		adapters:        adapters,
		schedulerMgr:    schedulerMgr,
		schedulerRunner: schedulerRunner,
		safetyMgr:       safetyMgr,
		settingsStore:   settingsStore,
		httpServer: &http.Server{
			Addr:              env.ServerAddress,
			Handler:           router,
			BaseContext:       func(net.Listener) context.Context { return lifetime },
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       120 * time.Second,
		},
	}

	// Setup middleware
	server.setupMiddleware(runTests)

	// Setup routes
	if err := server.setupRoutes(); err != nil {
		cancelLifetime()
		return nil, fmt.Errorf("failed to setup routes: %w", err)
	}

	if env.AgentBackgroundReviewEnabled {
		ag.EnableBackgroundReviewCadence(env.AgentBackgroundMemoryReviewEvery, env.AgentBackgroundSkillReviewEvery, 30*time.Second, func(ctx context.Context, message string) error {
			return routes.Send(ctx, channel.DestinationFromContext(ctx), message)
		})
	}

	configureVectors := func(st settings.Settings) {
		base, key := st.EmbeddingConnection()
		vectors.Configure(st.EmbeddingEnabled, st.VectorBackend, embedding.Client{BaseURL: base, Key: key, Model: st.EmbeddingModel}, embedding.Sources{Skills: st.EmbeddingSkills, History: st.EmbeddingHistory})
	}
	settingsStore.OnChange(configureVectors)
	configureVectors(settingsStore.Get())
	return server, nil
}

// setupMiddleware configures all middleware
func (s *Server) setupMiddleware(runTests bool) {
	// Recovery middleware
	s.router.Use(gin.Recovery(), middleware.ConfigureCookies(s.env.HostURL, s.env.InstanceName))

	// Logger middleware
	s.router.Use(gin.Logger())

	// Chat multipart uploads enforce their own bounded streaming limit.
	s.router.Use(func(c *gin.Context) {
		isChatUpload := c.Request.Method == http.MethodPost && c.FullPath() == "/chat/send" &&
			c.ContentType() == "multipart/form-data"
		if c.Request.Body != nil && !isChatUpload {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		}
		c.Next()
	})

	// CORS middleware
	s.router.Use(middleware.SetupCORS(s.env))

	// Rate limiting middleware configs
	rateLimitConfigs := map[string][]ratelimit.Limit{
		// ── Users ──────────────────────────────────────────────────────────
		"POST:/api/v1/users/register": {
			{Count: 6, Period: time.Second, KeyPrefix: "register_s"},
			{Count: 60, Period: time.Minute, KeyPrefix: "register_m"},
			{Count: 600, Period: time.Hour, KeyPrefix: "register_h"},
		},
		"GET:/api/v1/users/own": {
			{Count: 6, Period: time.Second, KeyPrefix: "own_s"},
			{Count: 60, Period: time.Minute, KeyPrefix: "own_m"},
			{Count: 600, Period: time.Hour, KeyPrefix: "own_h"},
		},
		"PUT:/api/v1/users/:id": {
			{Count: 6, Period: time.Second, KeyPrefix: "user_update_s"},
			{Count: 60, Period: time.Minute, KeyPrefix: "user_update_m"},
			{Count: 600, Period: time.Hour, KeyPrefix: "user_update_h"},
		},
		"GET:/api/v1/users": {
			{Count: 6, Period: time.Second, KeyPrefix: "user_list_s"},
			{Count: 60, Period: time.Minute, KeyPrefix: "user_list_m"},
			{Count: 600, Period: time.Hour, KeyPrefix: "user_list_h"},
		},

		// ── Auth ───────────────────────────────────────────────────────────
		"POST:/api/v1/auth/login": {
			{Count: 2, Period: time.Second, KeyPrefix: "login_s"},
			{Count: 20, Period: time.Minute, KeyPrefix: "login_m"},
			{Count: 100, Period: time.Hour, KeyPrefix: "login_h"},
		},
		"POST:/api/v1/auth/logout": {
			{Count: 5, Period: time.Second, KeyPrefix: "logout_s"},
			{Count: 50, Period: time.Minute, KeyPrefix: "logout_m"},
		},

		// ── Captcha ────────────────────────────────────────────────────────
		"GET:/api/v1/captcha": {
			{Count: 5, Period: time.Second, KeyPrefix: "captcha_s"},
			{Count: 50, Period: time.Minute, KeyPrefix: "captcha_m"},
			{Count: 500, Period: time.Hour, KeyPrefix: "captcha_h"},
		},

		// ── Swagger Docs ───────────────────────────────────────────────────
		"GET:/docs/*any": {
			{Count: 10, Period: time.Second, KeyPrefix: "docs_s"},
			{Count: 50, Period: time.Minute, KeyPrefix: "docs_m"},
		},

		// ── Agent ──────────────────────────────────────────────────────────
		"POST:/api/v1/agent/chat": {
			{Count: 10, Period: time.Second, KeyPrefix: "agent_chat_s"},
			{Count: 100, Period: time.Minute, KeyPrefix: "agent_chat_m"},
		},
		"GET:/api/v1/agent/chat/stream": {
			{Count: 10, Period: time.Second, KeyPrefix: "agent_stream_s"},
			{Count: 100, Period: time.Minute, KeyPrefix: "agent_stream_m"},
		},
		"POST:/api/v1/agent/chat/stream": {
			{Count: 10, Period: time.Second, KeyPrefix: "agent_stream_p_s"},
			{Count: 100, Period: time.Minute, KeyPrefix: "agent_stream_p_m"},
		},
		"GET:/api/v1/agent/prompt": {
			{Count: 20, Period: time.Second, KeyPrefix: "agent_prompt_s"},
			{Count: 200, Period: time.Minute, KeyPrefix: "agent_prompt_m"},
		},
		"PUT:/api/v1/agent/prompt": {
			{Count: 5, Period: time.Second, KeyPrefix: "agent_prompt_put_s"},
			{Count: 50, Period: time.Minute, KeyPrefix: "agent_prompt_put_m"},
		},
		"POST:/api/v1/agent/prompt/preview": {
			{Count: 15, Period: time.Second, KeyPrefix: "agent_preview_s"},
			{Count: 150, Period: time.Minute, KeyPrefix: "agent_preview_m"},
		},
	}

	if runTests {
		for route, limits := range rateLimitConfigs {
			for i := range limits {
				limits[i].Count *= 10
			}
			rateLimitConfigs[route] = limits
		}
	}

	s.router.Use(middleware.SetupRateLimit(s.logger, s.cache, s.env.SubPath, rateLimitConfigs))
}

// setupRoutes configures all routes
func (s *Server) setupRoutes() error {
	// Initialize services
	userService := services.NewUserService(s.db.Users, s.db.Roles, s.logger, s.env, s.cache)
	captchaService := services.NewCaptchaService(s.cache, s.logger, s.env.CaptchaEnabled)
	authService := services.NewAuthService(s.db.Users, s.db.Roles, s.cache, captchaService, s.logger, s.env)

	// Initialize handlers
	userHandler := handlers.NewUserHandler(userService, s.logger)
	authHandler := handlers.NewAuthHandler(authService, s.logger)
	captchaHandler := handlers.NewCaptchaHandler(captchaService, s.logger)
	agentHandler := handlers.NewAgentHandler(s.agent, s.logger)
	webHandler := handlers.NewWebHandler(s.agent, s.schedulerMgr, s.safetyMgr, s.settingsStore, s.env, s.logger)
	if s.browserClient != nil {
		webHandler.SetBrowser(s.browserClient)
	}
	webHandler.SetEmbeddingService(s.vectors)
	webHandler.SetLifetime(s.lifetime)
	webHandler.SetAuth(authService, captchaService, s.db.Users, s.db.Roles, s.cache)

	// Register Web Panel (templ + htmx)
	webHandler.RegisterRoutes(s.router)

	authMiddleware := middleware.Auth(s.db.Users, s.db.Roles, s.cache, s.env.JWTSecret)

	requirePermission := func(permission types.Permission) gin.HandlerFunc {
		return middleware.RequirePermission(permission)
	}

	// Register routes on both /api/v1 and subPath/api/v1
	registerV1Routes := func(v1 *gin.RouterGroup) {
		authHandler.RegisterRoutes(v1)
		captchaHandler.RegisterRoutes(v1)
		userHandler.RegisterRoutes(v1, requirePermission, authMiddleware)
		agentHandler.RegisterRoutes(v1, requirePermission, authMiddleware)
	}

	// Register on /api/v1
	registerV1Routes(s.router.Group(s.env.GetApiV1Url()))

	// Register on subPath/api/v1 if subPath exists
	if s.env.SubPath != "" {
		registerV1Routes(s.router.Group(s.env.GetApiV1UrlWithSubPath()))
	}

	if s.env.SwaggerUser == "" || s.env.SwaggerPassword == "" {
		return nil
	}
	// Configure Swagger base path and schemes
	docs.SwaggerInfo.Host = strings.TrimPrefix(strings.TrimPrefix(s.env.HostURL, "http://"), "https://")
	docs.SwaggerInfo.BasePath = s.env.GetApiV1UrlWithSubPath()
	if strings.HasPrefix(s.env.HostURL, "https://") {
		docs.SwaggerInfo.Schemes = []string{"https"}
	} else {
		docs.SwaggerInfo.Schemes = []string{"http"}
	}

	// Helper to register Swagger docs with authentication
	registerSwaggerDocs := func(path string) {
		docsGroup := s.router.Group(path)
		docsGroup.Use(gin.BasicAuth(gin.Accounts{
			s.env.SwaggerUser: s.env.SwaggerPassword,
		}))
		docsGroup.GET("/*any", ginSwagger.WrapHandler(swagFiles.Handler))
	}

	registerSwaggerDocs("/docs")
	if s.env.SubPath != "" {
		registerSwaggerDocs(s.env.SubPath + "/docs")
	}

	return nil
}

// Start starts the HTTP server and Telegram bot if configured
func (s *Server) Start() error {
	certFile, keyFile := s.env.TLSCertFile, s.env.TLSKeyFile
	if (certFile == "") != (keyFile == "") {
		return fmt.Errorf("set both TLS_CERT_FILE and TLS_KEY_FILE to enable TLS")
	}
	s.logger.Info("starting server", map[string]any{
		"addr": s.httpServer.Addr,
	})

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	for _, a := range s.adapters {
		a.Start(&transport.Gateway{
			Chat: transport.Chat{Agent: s.agent, Safety: s.safetyMgr}, ChannelID: a.ChannelID(), Logger: s.logger, Workspace: s.env.WorkspaceDir,
			Transcriber: func() attachments.Transcriber { return s.settingsStore.Get().Transcriber() },
		})
	}

	if s.schedulerRunner != nil {
		s.schedulerRunner.Start()
	}

	errChan := make(chan error, 1)
	go func() {
		var err error
		if certFile != "" {
			err = s.httpServer.ListenAndServeTLS(certFile, keyFile)
		} else {
			err = s.httpServer.ListenAndServe()
		}
		if err != nil && err != http.ErrServerClosed {
			errChan <- fmt.Errorf("failed to start server: %w", err)
		}
	}()

	select {
	case err := <-errChan:
		return err
	case sig := <-quit:
		signal.Stop(quit)
		s.logger.Info("received shutdown signal", map[string]any{
			"signal": sig.String(),
		})
		return s.Shutdown()
	}
}

// Shutdown gracefully shuts down the server and its background tasks
func (s *Server) Shutdown() error {
	// Cancel long polls, streams and detached web turns before draining HTTP.
	s.cancelLifetime()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, a := range s.adapters {
		a.Stop()
	}
	if s.schedulerRunner != nil {
		s.logger.Info("stopping scheduler runner", nil)
		s.schedulerRunner.Stop()
	}

	var shutdownErr error
	if err := s.httpServer.Shutdown(ctx); err != nil {
		shutdownErr = fmt.Errorf("server shutdown failed: %w", err)
		_ = s.httpServer.Close()
	}

	if s.vectors != nil {
		s.vectors.Close()
	}
	if s.agent != nil {
		s.agent.StopBackgroundReview()
	}
	if s.browserClient != nil {
		browserCtx, stopBrowser := context.WithTimeout(ctx, 5*time.Second)
		if err := s.browserClient.Shutdown(browserCtx); err != nil {
			s.logger.Warn("browser shutdown incomplete", nil)
		}
		stopBrowser()
	}
	if err := s.cache.Close(); err != nil {
		s.logger.Warn("cache close warning", map[string]any{"error": err})
	}

	if err := s.db.Close(ctx); err != nil {
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("database disconnect failed: %w", err))
	}
	return shutdownErr
}

// GetRouter returns the Gin router
func (s *Server) GetRouter() *gin.Engine {
	return s.router
}

// GetAgent returns the underlying Agent instance
func (s *Server) GetAgent() *agent.Agent {
	return s.agent
}
