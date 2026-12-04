package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
)

// AgentHandler provides REST and SSE endpoints for agent interactions and prompt inspection.
type AgentHandler struct {
	agent  *agent.Agent
	logger *logger.Logger
}

// NewAgentHandler creates a new AgentHandler.
func NewAgentHandler(ag *agent.Agent, log *logger.Logger) *AgentHandler {
	return &AgentHandler{
		agent:  ag,
		logger: log,
	}
}

// RegisterRoutes registers all agent endpoints on the router group.
func (h *AgentHandler) RegisterRoutes(rg *gin.RouterGroup, requirePerm func(types.Permission) gin.HandlerFunc, authMiddleware gin.HandlerFunc) {
	agentGroup := rg.Group("/agent")
	if authMiddleware != nil {
		agentGroup.Use(authMiddleware)
	}
	register := func(method, path string, permission types.Permission, handler gin.HandlerFunc) {
		if requirePerm == nil {
			agentGroup.Handle(method, path, handler)
			return
		}
		agentGroup.Handle(method, path, requirePerm(permission), handler)
	}

	// Chat endpoints
	register(http.MethodPost, "/chat", types.PermissionAgentChat, h.Chat)
	register(http.MethodGet, "/chat/stream", types.PermissionAgentChat, h.ChatStream)
	register(http.MethodPost, "/chat/stream", types.PermissionAgentChat, h.ChatStream)

	// Prompt Inspector & Editor endpoints
	register(http.MethodGet, "/prompt", types.PermissionAgentPromptRead, h.GetPrompt)
	register(http.MethodPut, "/prompt", types.PermissionAgentPromptWrite, h.UpdatePrompt)
	register(http.MethodPost, "/prompt/preview", types.PermissionAgentPromptRead, h.PreviewPrompt)

	// Session history endpoints
	register(http.MethodGet, "/sessions/:id", types.PermissionAgentChat, h.GetSessionHistory)
	register(http.MethodDelete, "/sessions/:id", types.PermissionAgentChat, h.ClearSessionHistory)

	// Capabilities & Memories
	register(http.MethodGet, "/tools", types.PermissionAgentChat, h.ListTools)
	register(http.MethodGet, "/memories", types.PermissionAgentPromptRead, h.ListMemories)
}

func apiTurnContext(c *gin.Context, sessionID string) context.Context {
	ctx := c.Request.Context()
	if auth, ok := middleware.GetAuthInfo(c); ok && slices.Contains(auth.Roles, "admin") {
		return tools.WithScheduleManagement(tools.WithAdminSessionHistory(ctx, sessionID))
	}
	return ctx
}

// Chat handles synchronous agent conversation turns.
func (h *AgentHandler) Chat(c *gin.Context) {
	var req types.AgentChatRequest
	if err := c.ShouldBindJSON(&req); err != nil || !agent.HasMessageText(req.Message) {
		response.Error(c, types.ErrBadRequest)
		return
	}

	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = uuid.New().String()
	}

	resp, err := h.agent.Process(apiTurnContext(c, sessionID), sessionID, req.Message)
	if err != nil {
		h.logger.Error("agent chat failed", map[string]any{"error": err.Error(), "session_id": sessionID})
		response.Error(c, &types.APIError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       types.CodeOperationFailed,
			Err:        err,
		})
		return
	}

	cachedTokens := 0
	if resp.Usage.PromptTokensDetails != nil {
		cachedTokens = resp.Usage.PromptTokensDetails.CachedTokens
	}

	cacheHitRatio := 0.0
	if resp.Usage.PromptTokens > 0 {
		cacheHitRatio = float64(cachedTokens) / float64(resp.Usage.PromptTokens)
	}

	chatResp := types.AgentChatResponse{
		SessionID: sessionID,
		Reply:     resp.Content,
		Usage: types.TokenUsageInfo{
			PromptTokens:        resp.Usage.PromptTokens,
			CompletionTokens:    resp.Usage.CompletionTokens,
			TotalTokens:         resp.Usage.TotalTokens,
			CachedTokens:        cachedTokens,
			CacheHitRatio:       cacheHitRatio,
			PromptCacheHitRatio: cacheHitRatio,
		},
	}

	response.Success(c, http.StatusOK, chatResp)
}

// ChatStream handles live streaming agent conversation via Server-Sent Events (SSE).
func (h *AgentHandler) ChatStream(c *gin.Context) {
	sessionID := strings.TrimSpace(c.Query("session_id"))
	message := strings.TrimSpace(c.Query("message"))

	// If sent via POST body
	if message == "" && c.Request.Method == http.MethodPost {
		var req types.AgentChatRequest
		if err := c.ShouldBindJSON(&req); err == nil {
			message = req.Message
			if req.SessionID != "" {
				sessionID = req.SessionID
			}
		}
	}

	if !agent.HasMessageText(message) {
		response.Error(c, types.ErrBadRequest)
		return
	}

	if sessionID == "" {
		sessionID = uuid.New().String()
	}

	// Prepare SSE response
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache, no-transform")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()

	sendSSE := func(eventType, data string) bool {
		payload := map[string]any{
			"type":       eventType,
			"session_id": sessionID,
			"data":       data,
		}
		b, _ := json.Marshal(payload)
		_, err := fmt.Fprintf(c.Writer, "data: %s\n\n", string(b))
		if err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}

	ctx := apiTurnContext(c, sessionID)

	// Initial session announcement
	sendSSE("start", sessionID)

	_, err := h.agent.ProcessStream(ctx, sessionID, message, func(event agent.AgentEvent) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		b, _ := json.Marshal(event)
		_, writeErr := fmt.Fprintf(c.Writer, "data: %s\n\n", string(b))
		if writeErr != nil {
			return writeErr
		}
		c.Writer.Flush()
		return nil
	})

	if err != nil {
		h.logger.Error("streaming failed", map[string]any{"error": err.Error(), "session_id": sessionID})
		sendSSE("error", err.Error())
	}
}

// GetPrompt returns the current SOUL.md persona and prompt cache analysis.
func (h *AgentHandler) GetPrompt(c *gin.Context) {
	pm := h.agent.GetPromptManager()
	sessionID := c.Query("session_id")
	memories, err := h.agent.GetMemoryManager().PreviewSessionFacts(c.Request.Context(), sessionID)
	if err != nil {
		response.Error(c, types.ErrInternalError)
		return
	}
	inspection := pm.InspectPrompt("", memories, nil)

	var sections []types.PromptSectionItem
	for _, s := range inspection.Sections {
		sections = append(sections, types.PromptSectionItem{
			Name:            s.Name,
			Content:         s.Content,
			EstimatedTokens: s.TokenCount,
			IsCacheable:     s.IsCacheable,
		})
	}

	rec := "Good cacheability ratio. Static prefix is preserved across interactions."
	tier := "Warm / Cacheable"
	if inspection.CacheRatioPercentage < 50.0 {
		rec = "Dynamic context is large. Keep SOUL.md rules concise to maximize prompt caching."
		tier = "Cold / High Dynamic Proportion"
	}

	res := types.PromptInspectResponse{
		SoulFilePath: pm.GetSoulFilePath(),
		SoulSource:   pm.SoulSource(),
		DefaultSoul:  pm.DefaultSoul(),
		SoulContent:  pm.GetSoul(),
		SystemPrompt: pm.BuildSystemPrompt(memories),
		Sections:     sections,
		CacheTier: types.CacheTierSummary{
			StaticPrefixTokens:  inspection.CacheableTokens,
			DynamicSuffixTokens: inspection.DynamicTokens,
			EstimatedTotal:      inspection.TotalEstimatedTokens,
			CacheablePercentage: inspection.CacheRatioPercentage,
			CacheTier:           tier,
			Recommendation:      rec,
		},
	}

	response.Success(c, http.StatusOK, res)
}

// UpdatePrompt updates the agent persona (SOUL.md) live on disk.
func (h *AgentHandler) UpdatePrompt(c *gin.Context) {
	var req types.UpdateSoulRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, types.ErrBadRequest)
		return
	}

	pm := h.agent.GetPromptManager()
	if err := pm.UpdateSoul(req.Content); err != nil {
		h.logger.Error("failed to update SOUL.md", map[string]any{"error": err.Error()})
		response.Error(c, types.ErrInternalError)
		return
	}

	h.logger.Info("SOUL.md updated via admin panel", map[string]any{"path": pm.GetSoulFilePath()})
	response.Success(c, http.StatusOK, gin.H{
		"message":   "Persona updated successfully",
		"soul_path": pm.GetSoulFilePath(),
	})
}

// PreviewPrompt simulates prompt construction with full caching metrics without calling the LLM.
func (h *AgentHandler) PreviewPrompt(c *gin.Context) {
	var req types.PromptPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, types.ErrBadRequest)
		return
	}

	inspection, err := h.agent.InspectSessionPromptWithSoul(c.Request.Context(), req.SessionID, req.Message, req.TemporarySoul)
	if err != nil {
		response.Error(c, types.ErrInternalError)
		return
	}

	var messages []types.PreviewMessage
	for _, m := range inspection.RawMessages {
		tokens := prompt.EstimateTokens(m.Content)
		isCache := m.Role == "system"
		messages = append(messages, types.PreviewMessage{
			Role:            m.Role,
			Content:         m.Content,
			EstimatedTokens: tokens,
			Cacheable:       isCache,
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

	tier := "Warm / Cacheable"
	rec := "Static instructions remain stable in prefix. Modern providers (like Anthropic / OpenAI on 9router) will reuse cached prompt tokens."
	if inspection.CacheRatioPercentage < 40.0 {
		tier = "Dynamic / Low Cache"
		rec = "Most estimated tokens come from the current query and recent conversation history."
	}

	resp := types.PromptPreviewResponse{
		Messages: messages,
		Sections: sections,
		CacheTier: types.CacheTierSummary{
			StaticPrefixTokens:  inspection.CacheableTokens,
			DynamicSuffixTokens: inspection.DynamicTokens,
			EstimatedTotal:      inspection.TotalEstimatedTokens,
			CacheablePercentage: inspection.CacheRatioPercentage,
			CacheTier:           tier,
			Recommendation:      rec,
		},
		TotalEstimatedTokens: inspection.TotalEstimatedTokens,
	}

	response.Success(c, http.StatusOK, resp)
}

// GetSessionHistory returns stored chat history for a session.
func (h *AgentHandler) GetSessionHistory(c *gin.Context) {
	sessionID := c.Param("id")
	if sessionID == "" {
		response.Error(c, types.ErrBadRequest)
		return
	}

	history, err := h.agent.GetSessionStore().GetHistory(c.Request.Context(), sessionID, 50)
	if err != nil {
		response.Error(c, types.ErrInternalError)
		return
	}

	response.Success(c, http.StatusOK, history)
}

// ClearSessionHistory deletes chat history for a session.
func (h *AgentHandler) ClearSessionHistory(c *gin.Context) {
	sessionID := c.Param("id")
	if sessionID == "" {
		response.Error(c, types.ErrBadRequest)
		return
	}

	if err := h.agent.ClearSession(c.Request.Context(), sessionID); err != nil {
		response.Error(c, types.ErrInternalError)
		return
	}

	response.Success(c, http.StatusOK, gin.H{"cleared": true, "session_id": sessionID})
}

// ListTools returns definitions of registered tools.
func (h *AgentHandler) ListTools(c *gin.Context) {
	reg := h.agent.GetToolsRegistry()
	var toolsList []types.ToolInfo
	for _, def := range reg.Definitions() {
		toolsList = append(toolsList, types.ToolInfo{
			Name:        def.Function.Name,
			Description: def.Function.Description,
			Parameters:  def.Function.Parameters,
		})
	}

	response.Success(c, http.StatusOK, toolsList)
}

// ListMemories returns active memories stored in SQLite.
func (h *AgentHandler) ListMemories(c *gin.Context) {
	keyword := strings.TrimSpace(c.Query("q"))
	ctx := c.Request.Context()

	var memories []string
	var err error
	if keyword != "" {
		memories, err = h.agent.GetMemoryManager().Search(ctx, keyword)
	} else {
		memories, err = h.agent.GetMemoryManager().List(ctx, 50)
	}

	if err != nil && err != io.EOF {
		response.Error(c, types.ErrInternalError)
		return
	}

	response.Success(c, http.StatusOK, memories)
}
