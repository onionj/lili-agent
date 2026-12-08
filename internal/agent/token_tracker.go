package agent

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/pkg/logger"
)

// TokenLogEntry represents a single LLM request's token footprint
type TokenLogEntry struct {
	ID               string    `json:"id"`
	SessionID        string    `json:"session_id"`
	Model            string    `json:"model"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CachedTokens     int       `json:"cached_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	DurationMs       int64     `json:"duration_ms"`
	ToolIterations   int       `json:"tool_iterations"`
	UserQuery        string    `json:"user_query"`
	CreatedAt        time.Time `json:"created_at"`
}

// TokenStatsSummary contains aggregated metrics for leak detection
type TokenStatsSummary struct {
	EmbeddingModels     []EmbeddingUsage `json:"embedding_models,omitempty"`
	TotalRequests       int              `json:"total_requests"`
	TotalPromptTokens   int64            `json:"total_prompt_tokens"`
	TotalCompletionToks int64            `json:"total_completion_tokens"`
	TotalCachedTokens   int64            `json:"total_cached_tokens"`
	TotalTokens         int64            `json:"total_tokens"`
	CacheHitPercentage  float64          `json:"cache_hit_percentage"`
	AvgTokensPerRequest float64          `json:"avg_tokens_per_request"`
	HasTokenLeakRisk    bool             `json:"has_token_leak_risk"`
	LeakRiskReason      string           `json:"leak_risk_reason"`
}

type EmbeddingUsage struct {
	Model                        string
	Requests, Tokens, Unreported int64
}

// EmbeddingObserver accounts for provider usage even if the request has just been canceled.
func (t *TokenTracker) EmbeddingObserver(log *logger.Logger) embedding.UsageObserver {
	if t == nil {
		return nil
	}
	return func(ctx context.Context, model string, tokens *int64) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := t.RecordEmbedding(writeCtx, model, tokens); err != nil {
			log.Warn("failed to record embedding usage", map[string]any{"error": err.Error()})
		}
	}
}

// RecordEmbedding counts each provider response once, including responses without a usage field.
func (t *TokenTracker) RecordEmbedding(ctx context.Context, model string, count *int64) error {
	var tokens, missing int64
	if count == nil {
		missing = 1
	} else {
		tokens = *count
	}
	_, err := t.db.ExecContext(ctx, `INSERT INTO agent_embedding_usage(model,requests,tokens,unreported) VALUES(?,1,?,?)
   ON CONFLICT(model) DO UPDATE SET requests=requests+1,tokens=tokens+excluded.tokens,unreported=unreported+excluded.unreported`, model, tokens, missing)
	return err
}

// TokenTracker logs and analyzes token usage
type TokenTracker struct {
	db *sql.DB
}

func NewTokenTracker(db *sql.DB) *TokenTracker {
	return &TokenTracker{db: db}
}

// RecordLog records a completed interaction turn
func (t *TokenTracker) RecordLog(ctx context.Context, sessionID, model, userQuery string, usage llm.Usage, durationMs int64, iterations int) error {
	id := uuid.New().String()
	now := time.Now().UTC()

	cached := 0
	if usage.PromptTokensDetails != nil {
		cached = usage.PromptTokensDetails.CachedTokens
	}

	snippet := userQuery
	if len(snippet) > 120 {
		snippet = snippet[:120] + "..."
	}

	query := `
	INSERT INTO agent_token_logs (
		id, session_id, model, prompt_tokens, completion_tokens,
		cached_tokens, total_tokens, duration_ms, tool_iterations,
		user_query, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	_, err := t.db.ExecContext(ctx, query,
		id, sessionID, model, usage.PromptTokens, usage.CompletionTokens,
		cached, usage.TotalTokens, durationMs, iterations,
		snippet, now,
	)
	return err
}

// GetSummary calculates overall token footprint and inspects for potential context leaks
func (t *TokenTracker) GetSummary(ctx context.Context) (TokenStatsSummary, error) {
	query := `
	SELECT 
		COUNT(*),
		COALESCE(SUM(prompt_tokens), 0),
		COALESCE(SUM(completion_tokens), 0),
		COALESCE(SUM(cached_tokens), 0),
		COALESCE(SUM(total_tokens), 0)
	FROM agent_token_logs`

	var s TokenStatsSummary
	err := t.db.QueryRowContext(ctx, query).Scan(
		&s.TotalRequests,
		&s.TotalPromptTokens,
		&s.TotalCompletionToks,
		&s.TotalCachedTokens,
		&s.TotalTokens,
	)
	if err != nil {
		return s, err
	}

	if s.TotalRequests > 0 {
		s.AvgTokensPerRequest = float64(s.TotalTokens) / float64(s.TotalRequests)
	}

	if s.TotalPromptTokens > 0 {
		s.CacheHitPercentage = (float64(s.TotalCachedTokens) / float64(s.TotalPromptTokens)) * 100.0
	}

	// Keep chat-only cache and per-turn metrics independent of indexing and searches.
	embeddingRows, err := t.db.QueryContext(ctx, "SELECT model,requests,tokens,unreported FROM agent_embedding_usage ORDER BY tokens DESC,model")
	if err != nil {
		return s, err
	}
	for embeddingRows.Next() {
		var row EmbeddingUsage
		if err := embeddingRows.Scan(&row.Model, &row.Requests, &row.Tokens, &row.Unreported); err != nil {
			embeddingRows.Close()
			return s, err
		}
		s.EmbeddingModels = append(s.EmbeddingModels, row)
		s.TotalTokens += row.Tokens
	}
	if err := embeddingRows.Err(); err != nil {
		embeddingRows.Close()
		return s, err
	}
	embeddingRows.Close()

	// ── Token Leak Detection Heuristics ──
	// Check if prompt tokens in the same session are growing uncontrollably (e.g. runaway loop)
	leakQuery := `
	SELECT session_id, prompt_tokens
	FROM agent_token_logs
	ORDER BY created_at DESC
	LIMIT 6`

	rows, err := t.db.QueryContext(ctx, leakQuery)
	if err == nil {
		defer rows.Close()
		type turn struct {
			sessionID string
			tokens    int
		}
		var turns []turn
		for rows.Next() {
			var tr turn
			if err := rows.Scan(&tr.sessionID, &tr.tokens); err == nil {
				turns = append(turns, tr)
			}
		}

		if len(turns) >= 3 {
			// Check if the same session had runaway token growth (>80,000 or 3x growth in 3 turns)
			latest := turns[0]
			sameSessionCount := 0
			allGrowing := true
			for i := 0; i < len(turns)-1; i++ {
				if turns[i].sessionID == latest.sessionID && turns[i+1].sessionID == latest.sessionID {
					sameSessionCount++
					if turns[i].tokens <= turns[i+1].tokens {
						allGrowing = false
					}
				}
			}

			// Only alert if there is an actual explosive runaway risk (>80k tokens or consecutive uncontrolled growth)
			if (latest.tokens > 80000) || (sameSessionCount >= 2 && allGrowing && latest.tokens > 30000) {
				s.HasTokenLeakRisk = true
				s.LeakRiskReason = fmt.Sprintf("حجم پرامپت در سشن %s به دلیل تاریخچه بسیار طولانی یا خروجی‌های حجیم ابزارها به %d توکن رسیده است. فشرده‌سازی خودکار سشن برای بهینه‌سازی فعال می‌شود.", latest.sessionID, latest.tokens)
			}
		}
	}

	return s, nil
}

// ListRecent returns recent token logs
func (t *TokenTracker) ListRecent(ctx context.Context, limit int) ([]TokenLogEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	return t.LogPage(ctx, limit, 0)
}

func (t *TokenTracker) LogPage(ctx context.Context, limit, offset int) ([]TokenLogEntry, error) {
	query := `
	SELECT id, session_id, model, prompt_tokens, completion_tokens,
	       cached_tokens, total_tokens, duration_ms, tool_iterations,
	       user_query, created_at
	FROM agent_token_logs
	ORDER BY created_at DESC, id DESC
	LIMIT ? OFFSET ?`

	rows, err := t.db.QueryContext(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var logs []TokenLogEntry
	for rows.Next() {
		var entry TokenLogEntry
		err := rows.Scan(
			&entry.ID, &entry.SessionID, &entry.Model, &entry.PromptTokens, &entry.CompletionTokens,
			&entry.CachedTokens, &entry.TotalTokens, &entry.DurationMs, &entry.ToolIterations,
			&entry.UserQuery, &entry.CreatedAt,
		)
		if err != nil {
			continue
		}
		logs = append(logs, entry)
	}
	return logs, rows.Err()
}
