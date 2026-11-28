package types

// AgentChatRequest defines the request body for standard agent chat.
type AgentChatRequest struct {
	SessionID   string   `json:"session_id"`
	Message     string   `json:"message" binding:"required"`
	Model       string   `json:"model,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
}

// ToolExecutionInfo records details about a tool run during a turn.
type ToolExecutionInfo struct {
	Name       string `json:"name"`
	Input      string `json:"input"`
	Output     string `json:"output"`
	DurationMs int64  `json:"duration_ms"`
}

// TokenUsageInfo summarizes token consumption and caching metrics.
type TokenUsageInfo struct {
	PromptTokens        int     `json:"prompt_tokens"`
	CompletionTokens    int     `json:"completion_tokens"`
	TotalTokens         int     `json:"total_tokens"`
	CachedTokens        int     `json:"cached_tokens"`
	CacheHitRatio       float64 `json:"cache_hit_ratio"`
	PromptCacheHitRatio float64 `json:"prompt_cache_hit_ratio"`
}

// AgentChatResponse is the response returned for synchronous agent chat.
type AgentChatResponse struct {
	SessionID     string              `json:"session_id"`
	Reply         string              `json:"reply"`
	ToolsExecuted []ToolExecutionInfo `json:"tools_executed,omitempty"`
	Usage         TokenUsageInfo      `json:"usage"`
}

// PromptSectionItem represents a distinct segment of the system prompt.
type PromptSectionItem struct {
	Name            string `json:"name"`
	Content         string `json:"content"`
	EstimatedTokens int    `json:"estimated_tokens"`
	IsCacheable     bool   `json:"is_cacheable"`
}

// CacheTierSummary summarizes prompt caching tiers for the UI.
type CacheTierSummary struct {
	StaticPrefixTokens  int     `json:"static_prefix_tokens"`
	DynamicSuffixTokens int     `json:"dynamic_suffix_tokens"`
	EstimatedTotal      int     `json:"estimated_total"`
	CacheablePercentage float64 `json:"cacheable_percentage"`
	CacheTier           string  `json:"cache_tier"`
	Recommendation      string  `json:"recommendation"`
}

// PromptInspectResponse exposes the entire prompt system for transparency and debugging.
type PromptInspectResponse struct {
	SoulFilePath string              `json:"soul_file_path"`
	SoulSource   string              `json:"soul_source"`
	DefaultSoul  string              `json:"default_soul"`
	SoulContent  string              `json:"soul_content"`
	SystemPrompt string              `json:"system_prompt"`
	Sections     []PromptSectionItem `json:"sections"`
	CacheTier    CacheTierSummary    `json:"cache_tier"`
}

// UpdateSoulRequest is used to update the persona/SOUL.md file from the UI.
type UpdateSoulRequest struct {
	Content string `json:"content" binding:"required"`
}

// PromptPreviewRequest allows the UI to preview what will be sent to the model in real-time.
type PromptPreviewRequest struct {
	SessionID     string `json:"session_id,omitempty"`
	Message       string `json:"message" binding:"required"`
	TemporarySoul string `json:"temporary_soul,omitempty"`
}

// PreviewMessage represents a message formatted for the model preview.
type PreviewMessage struct {
	Role            string `json:"role"`
	Content         string `json:"content"`
	EstimatedTokens int    `json:"estimated_tokens"`
	Cacheable       bool   `json:"cacheable"`
}

// PromptPreviewResponse returns the detailed breakdown of the exact prompt payload.
type PromptPreviewResponse struct {
	Messages             []PreviewMessage    `json:"messages"`
	Sections             []PromptSectionItem `json:"sections"`
	CacheTier            CacheTierSummary    `json:"cache_tier"`
	TotalEstimatedTokens int                 `json:"total_estimated_tokens"`
}

// ToolInfo is exposed to the UI panel to list registered capabilities.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// MemoryEntry represents a persistent agent memory record.
type MemoryEntry struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	UpdatedAt string `json:"updated_at"`
}
