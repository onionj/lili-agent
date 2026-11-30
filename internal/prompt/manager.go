package prompt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/prompts"
)

// PromptSection represents an annotated portion of the full prompt
type PromptSection struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Content     string `json:"content"`
	TokenCount  int    `json:"token_count"`
	IsCacheable bool   `json:"is_cacheable"`
	CacheTier   string `json:"cache_tier"` // "Static Prefix (Prompt Cacheable)" vs "Dynamic Suffix"
}

// PromptInspectionResult gives a transparent breakdown of the entire model payload
type PromptInspectionResult struct {
	TotalEstimatedTokens int             `json:"total_estimated_tokens"`
	CacheableTokens      int             `json:"cacheable_tokens"`
	DynamicTokens        int             `json:"dynamic_tokens"`
	CacheRatioPercentage float64         `json:"cache_ratio_percentage"`
	Sections             []PromptSection `json:"sections"`
	RawMessages          []llm.Message   `json:"raw_messages"`
}

// Manager manages system prompt, persona (SOUL.md), and context assembling
type Manager struct {
	mu           sync.RWMutex
	soulFilePath string
	db           *sql.DB
	source       string
	soulCache    string
	rulesCache   string
}

// NewManager creates a new prompt manager
func NewManager(soulFilePath string) *Manager {
	if soulFilePath == "" {
		soulFilePath = "prompts/SOUL.md"
	}
	if filepath.Clean(soulFilePath) == "SOUL.md" {
		if _, err := os.Stat(soulFilePath); os.IsNotExist(err) {
			if _, err := os.Stat("prompts/SOUL.md"); err == nil {
				soulFilePath = "prompts/SOUL.md"
			}
		}
	}
	m := &Manager{
		soulFilePath: soulFilePath,
	}
	_ = m.reloadSoul()
	return m
}

// NewDatabaseManager uses the embedded rules and stores panel edits in SQLite.
func NewDatabaseManager(db *sql.DB, optionalSoulFile string) (*Manager, error) {
	m := &Manager{db: db, soulFilePath: optionalSoulFile}
	return m, m.reloadSoul()
}

func (m *Manager) DefaultSoul() string {
	return strings.TrimSpace(prompts.Soul)
}

func (m *Manager) SoulSource() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.source
}

func StoreSoulOverride(ctx context.Context, db *sql.DB, content string) error {
	if strings.TrimSpace(content) == "" {
		_, err := db.ExecContext(ctx, "DELETE FROM agent_settings WHERE key = 'soul_override'")
		return err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO agent_settings (key, value, updated_at)
		VALUES ('soul_override', ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, content)
	return err
}

func (m *Manager) reloadSoul() error {
	if m.db != nil {
		m.soulCache = m.DefaultSoul()
		m.source = "Built-in"
		m.rulesCache = strings.TrimSpace(prompts.Agents) + "\n\n---\n\n" + strings.TrimSpace(prompts.Tools)
		if m.soulFilePath != "" {
			path := m.soulFilePath
			content, err := os.ReadFile(path)
			if os.IsNotExist(err) && filepath.Clean(path) == "SOUL.md" {
				path = "prompts/SOUL.md"
				content, err = os.ReadFile(path)
			}
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if strings.TrimSpace(string(content)) != "" {
				m.soulCache, m.source = strings.TrimSpace(string(content)), path
			}
		}
		var override string
		err := m.db.QueryRow("SELECT value FROM agent_settings WHERE key = 'soul_override'").Scan(&override)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		m.soulCache, m.source = override, "Database override"
		return nil
	}
	m.source = m.soulFilePath
	if content, err := os.ReadFile(m.soulFilePath); err == nil && len(content) > 0 {
		m.soulCache = strings.TrimSpace(string(content))
	} else {
		m.soulCache = "# Lili Agent\nYou are Lili, an authentic AI companion and engineer."
	}

	var parts []string
	dir := filepath.Dir(m.soulFilePath)
	for _, name := range []string{"AGENTS.md", "TOOLS.md"} {
		content, err := os.ReadFile(filepath.Join("prompts", name))
		if dir != "." && dir != "prompts" {
			if custom, customErr := os.ReadFile(filepath.Join(dir, name)); customErr == nil {
				content, err = custom, nil
			}
		}
		if err == nil && len(content) > 0 {
			parts = append(parts, strings.TrimSpace(string(content)))
		}
	}

	m.rulesCache = strings.Join(parts, "\n\n---\n\n")
	return nil
}

// ReloadSoul re-reads SOUL.md from disk into memory cache
func (m *Manager) ReloadSoul() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reloadSoul()
}

// GetSoul returns current soul content
func (m *Manager) GetSoul() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.soulCache
}

func (m *Manager) staticInstructions(soul string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if soul == "" {
		soul = m.soulCache
	}
	if m.rulesCache == "" {
		return soul
	}
	return soul + "\n\n---\n\n" + m.rulesCache
}

// GetSoulFilePath returns the path to the soul file
func (m *Manager) GetSoulFilePath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.soulFilePath
}

// UpdateSoul updates and saves the soul content to disk
func (m *Manager) UpdateSoul(newContent string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.db != nil {
		if err := StoreSoulOverride(context.Background(), m.db, newContent); err != nil {
			return err
		}
		return m.reloadSoul()
	}
	if err := os.WriteFile(m.soulFilePath, []byte(newContent), 0644); err != nil {
		return fmt.Errorf("failed to write soul file: %w", err)
	}
	m.soulCache = newContent
	return nil
}

// EstimateTokens provides a rough token estimate (approx 3.5 chars per token for mixed languages)
func EstimateTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	// Heuristic accounting for English, Persian, and code symbols
	words := len(strings.Fields(text))
	chars := len([]rune(text))
	est := (chars / 4) + (words / 3)
	if est < 1 {
		return 1
	}
	return est
}

// BuildSystemPrompt constructs the consolidated system prompt using the loaded soul
func (m *Manager) BuildSystemPrompt(memories []string) string {
	return m.BuildSystemPromptWithSoul(m.GetSoul(), memories)
}

// BuildSystemPromptWithSoul constructs the system prompt using provided soul content
func (m *Manager) BuildSystemPromptWithSoul(soulContent string, memories []string) string {
	return m.buildSystemPrompt(Environment{CreatedAt: time.Now()}, soulContent, memories)
}

func (m *Manager) buildSystemPrompt(env Environment, soulContent string, memories []string) string {
	var sb strings.Builder

	// 1. Soul & Persona (Static)
	sb.WriteString(m.staticInstructions(soulContent))
	sb.WriteString("\n\n")

	// 2. Environment fixed at session creation
	sb.WriteString("## Environment\n- " + env.description() + "\n\n")

	// 3. Persistent Memory / Facts
	if len(memories) > 0 {
		sb.WriteString("## Pinned Memory Snapshot\n")
		for _, mem := range memories {
			sb.WriteString(fmt.Sprintf("- %s\n", strings.TrimSpace(mem)))
		}
		sb.WriteString("\n")
	}

	return strings.TrimSpace(sb.String())
}

// AssembleMessages builds the final messages array for LLM completion
func (m *Manager) AssembleMessages(userQuery string, memories []string, history []llm.Message) []llm.Message {
	return m.AssembleSessionMessages(Environment{CreatedAt: time.Now()}, userQuery, memories, history)
}

// AssembleSessionMessages uses the conversation’s persisted creation environment.
func (m *Manager) AssembleSessionMessages(env Environment, userQuery string, memories []string, history []llm.Message) []llm.Message {
	return m.assembleMessages(env, m.GetSoul(), userQuery, memories, history)
}

func (m *Manager) assembleMessages(env Environment, soulContent, userQuery string, memories []string, history []llm.Message) []llm.Message {
	systemPrompt := m.buildSystemPrompt(env, soulContent, memories)

	messages := make([]llm.Message, 0, len(history)+2)
	messages = append(messages, llm.Message{
		Role:    llm.RoleSystem,
		Content: systemPrompt,
	})

	// Add historical turns
	messages = append(messages, history...)

	// Add current user prompt if provided
	if userQuery != "" {
		messages = append(messages, llm.Message{
			Role:    llm.RoleUser,
			Content: userQuery,
		})
	}

	return messages
}

// InspectPrompt provides a detailed, transparent breakdown of the prompt payload and caching efficiency
func (m *Manager) InspectPrompt(userQuery string, memories []string, history []llm.Message, toolDefs ...[]llm.ToolDefinition) PromptInspectionResult {
	return m.InspectPromptWithCustomSoul(m.GetSoul(), userQuery, memories, history, toolDefs...)
}

// InspectPromptWithCustomSoul inspects the prompt layout using custom soul content (useful for previewing edits in the UI)
func (m *Manager) InspectPromptWithCustomSoul(soulContent string, userQuery string, memories []string, history []llm.Message, toolDefs ...[]llm.ToolDefinition) PromptInspectionResult {
	return m.InspectSessionMessages(Environment{CreatedAt: time.Now()}, soulContent, userQuery, memories, history, toolDefs...)
}

func (m *Manager) InspectSessionMessages(env Environment, soulContent, userQuery string, memories []string, history []llm.Message, toolDefs ...[]llm.ToolDefinition) PromptInspectionResult {
	staticContent := m.staticInstructions(soulContent)
	envContent := env.description()

	var memoryContent string
	if len(memories) > 0 {
		memoryContent = strings.Join(memories, "\n- ")
	}

	sections := make([]PromptSection, 0)

	// Section 1: Soul (Static Prefix -> Cacheable)
	soulTokens := EstimateTokens(staticContent)
	sections = append(sections, PromptSection{
		Name:        "Persona and operating instructions",
		Role:        llm.RoleSystem,
		Content:     staticContent,
		TokenCount:  soulTokens,
		IsCacheable: true,
		CacheTier:   "Static Prefix (Prompt Cacheable)",
	})

	// Section 2: Registered Tools Definitions (Static Prefix -> Prompt Cacheable)
	if len(toolDefs) > 0 && len(toolDefs[0]) > 0 {
		var toolSb strings.Builder
		for _, td := range toolDefs[0] {
			toolSb.WriteString(fmt.Sprintf("### %s\n%s\n\n", td.Function.Name, td.Function.Description))
		}
		toolStr := strings.TrimSpace(toolSb.String())
		toolTokens := EstimateTokens(toolStr)
		sections = append(sections, PromptSection{
			Name:        fmt.Sprintf("Registered Tool Definitions (%d Tools)", len(toolDefs[0])),
			Role:        llm.RoleSystem,
			Content:     toolStr,
			TokenCount:  toolTokens,
			IsCacheable: true,
			CacheTier:   "Static Prefix (Prompt Cacheable)",
		})
	}

	// Section 3: Environment
	envTokens := EstimateTokens(envContent)
	sections = append(sections, PromptSection{
		Name:        "System Environment Context",
		Role:        llm.RoleSystem,
		Content:     envContent,
		TokenCount:  envTokens,
		IsCacheable: true,
		CacheTier:   "Static Prefix (Prompt Cacheable)",
	})

	// Section 4: Memories
	if memoryContent != "" {
		memTokens := EstimateTokens(memoryContent)
		sections = append(sections, PromptSection{
			Name:        "Pinned memory snapshot",
			Role:        llm.RoleSystem,
			Content:     memoryContent,
			TokenCount:  memTokens,
			IsCacheable: true,
			CacheTier:   "Session Prefix (Prompt Cacheable)",
		})
	}

	// Section 4: History
	for i, h := range history {
		hTokens := EstimateTokens(h.Content)
		// Early history in long chats can also be cached by providers that support mid-prompt breakpoints
		isHistoryEarly := i < len(history)-2
		tier := "Dynamic Turn"
		if isHistoryEarly {
			tier = "History Prefix (Cache Candidate)"
		}

		sections = append(sections, PromptSection{
			Name:        fmt.Sprintf("History Turn #%d (%s)", i+1, h.Role),
			Role:        h.Role,
			Content:     h.Content,
			TokenCount:  hTokens,
			IsCacheable: isHistoryEarly,
			CacheTier:   tier,
		})
	}

	// Section 5: Current Query
	if userQuery != "" {
		qTokens := EstimateTokens(userQuery)
		sections = append(sections, PromptSection{
			Name:        "Current User Prompt",
			Role:        llm.RoleUser,
			Content:     userQuery,
			TokenCount:  qTokens,
			IsCacheable: false,
			CacheTier:   "Dynamic Suffix (Uncached)",
		})
	}

	totalTokens := 0
	cacheableTokens := 0
	for _, sec := range sections {
		totalTokens += sec.TokenCount
		if sec.IsCacheable {
			cacheableTokens += sec.TokenCount
		}
	}

	dynamicTokens := totalTokens - cacheableTokens
	cacheRatio := 0.0
	if totalTokens > 0 {
		cacheRatio = (float64(cacheableTokens) / float64(totalTokens)) * 100.0
	}

	rawMessages := m.assembleMessages(env, soulContent, userQuery, memories, history)

	return PromptInspectionResult{
		TotalEstimatedTokens: totalTokens,
		CacheableTokens:      cacheableTokens,
		DynamicTokens:        dynamicTokens,
		CacheRatioPercentage: cacheRatio,
		Sections:             sections,
		RawMessages:          rawMessages,
	}
}
