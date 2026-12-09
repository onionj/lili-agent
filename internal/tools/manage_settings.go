package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/settings"
)

// ManageSettingsTool allows Lili to view and dynamically update system settings
type ManageSettingsTool struct {
	store           *settings.Store
	embeddingStatus func() map[string]string
}

func NewManageSettingsTool(store *settings.Store) *ManageSettingsTool {
	return &ManageSettingsTool{store: store}
}

func (t *ManageSettingsTool) SetEmbeddingStatus(status func() map[string]string) {
	t.embeddingStatus = status
}

func (t *ManageSettingsTool) Name() string {
	return "manage_settings"
}

func (t *ManageSettingsTool) Description() string {
	return "Inspects or updates Lili's runtime settings. Use update_embedding for semantic search or its provider, update_stt for voice transcription, and update for general settings. For Telegram not responding, inspect the effective allowlist first."
}

func (t *ManageSettingsTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"get", "update", "update_embedding", "update_stt"},
				"description": "Use 'get' to inspect settings, 'update_embedding' for only embedding settings, 'update_stt' for only speech-to-text, or 'update' for other settings. Omit fields the user did not ask to change.",
			},
			"embedding_skills":   map[string]any{"type": "boolean", "description": "Send workspace skill names and descriptions to the embedding endpoint. Enable on user request."},
			"embedding_history":  map[string]any{"type": "boolean", "description": "Send visible chat message text, including existing conversations, to the embedding endpoint. Enable on user request."},
			"embedding_enabled":  map[string]any{"type": "boolean", "description": "On user request, send facts, queries and explicitly selected sources to the embeddings endpoint (defaults to the chat router)."},
			"embedding_model":    map[string]any{"type": "string", "description": "Embedding model ID supported by that endpoint."},
			"embedding_base_url": map[string]any{"type": "string", "description": "OpenAI-compatible embedding API base URL on user request. For local Ollama use http://127.0.0.1:11434/v1 if reachable from Lili. An empty value uses the chat router."},
			"stt_base_url":       map[string]any{"type": "string", "description": "Base URL for an OpenAI-compatible speech-to-text provider serving /audio/transcriptions under this base. Empty uses the chat router. Change on user request."},
			"stt_model":          map[string]any{"type": "string", "description": "Speech-to-text model ID supported by the selected provider."},
			"stt_enabled":        map[string]any{"type": "boolean", "description": "Enable or disable voice transcription on user request."},
			"model": map[string]any{
				"type":        "string",
				"description": "Optional: New LLM model name (e.g. 'anthropic/claude-3.5-sonnet', 'openai/gpt-4o', etc.)",
			},
			"default_language": map[string]any{
				"type":        "string",
				"enum":        locale.Codes(),
				"description": "Optional: Default interface and agent language",
			},
			"max_tool_iterations": map[string]any{
				"type":        "integer",
				"minimum":     0,
				"description": "Maximum tool iterations per turn. Set 0 for no iteration limit.",
			},
			"max_history_turns": map[string]any{
				"type":        "integer",
				"description": "Optional: Maximum conversation turns to include in history context",
			},
			"code_timeout_seconds": map[string]any{
				"type":        "integer",
				"description": "Optional: Code execution timeout in seconds",
			},
			"schedule_idle_seconds": map[string]any{
				"type": "integer", "minimum": 0,
				"description": "Scheduled model task inactivity limit in seconds. Zero disables the inactivity watchdog.",
			},
			"schedule_model_seconds": map[string]any{
				"type": "integer", "minimum": 1,
				"description": "Time limit in seconds for each model request in a scheduled task.",
			},
			"schedule_script_seconds": map[string]any{
				"type": "integer", "minimum": 1,
				"description": "Time limit in seconds for a directly scheduled script.",
			},
		},
		"required": []string{"action"},
	}
}

type manageSettingsArgs struct {
	EmbeddingSkills       *bool   `json:"embedding_skills"`
	EmbeddingHistory      *bool   `json:"embedding_history"`
	EmbeddingEnabled      *bool   `json:"embedding_enabled"`
	EmbeddingModel        *string `json:"embedding_model"`
	EmbeddingBaseURL      *string `json:"embedding_base_url"`
	STTBaseURL            *string `json:"stt_base_url"`
	STTModel              *string `json:"stt_model"`
	STTEnabled            *bool   `json:"stt_enabled"`
	Action                string  `json:"action"`
	Model                 *string `json:"model,omitempty"`
	DefaultLanguage       *string `json:"default_language,omitempty"`
	MaxToolIterations     *int    `json:"max_tool_iterations,omitempty"`
	MaxHistoryTurns       *int    `json:"max_history_turns,omitempty"`
	CodeTimeoutSeconds    *int    `json:"code_timeout_seconds,omitempty"`
	ScheduleIdleSeconds   *int    `json:"schedule_idle_seconds,omitempty"`
	ScheduleModelSeconds  *int    `json:"schedule_model_seconds,omitempty"`
	ScheduleScriptSeconds *int    `json:"schedule_script_seconds,omitempty"`
	SafetyGuardEnabled    *bool   `json:"safety_guard_enabled,omitempty"`
}

func (t *ManageSettingsTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if t.store == nil {
		return nil, fmt.Errorf("settings store is unavailable")
	}

	var args manageSettingsArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	current := t.store.Get()

	action := strings.ToLower(args.Action)
	if action == "get" {
		info := map[string]string{"state": "off"}
		if t.embeddingStatus != nil {
			info = t.embeddingStatus()
		}
		embeddingURL, _ := current.EmbeddingConnection()
		sttURL, _ := current.TranscriptionConnection()
		if !embedding.ValidBaseURL(embeddingURL) {
			embeddingURL = ""
		}
		if !embedding.ValidBaseURL(sttURL) {
			sttURL = ""
		}
		return map[string]any{
			"status":                     "success",
			"embedding_skills":           current.EmbeddingSkills,
			"embedding_history":          current.EmbeddingHistory,
			"embedding_enabled":          current.EmbeddingEnabled,
			"vector_backend":             current.VectorBackend,
			"embedding_origin":           current.EmbeddingOrigin(),
			"embedding_state":            info["state"],
			"embedding_error":            info["last_error"],
			"embedding_model":            current.EmbeddingModel,
			"embedding_base_url":         embeddingURL,
			"embedding_uses_chat_router": current.EmbeddingBaseURL == "",
			"stt_base_url":               sttURL,
			"stt_uses_chat_router":       current.STTBaseURL == "",
			"stt_model":                  current.STTModel,
			"stt_enabled":                current.STTEnabled,
			"telegram_allowlist_status":  current.TelegramAllowlistStatus(),
			"model":                      current.RouterModel,
			"default_language":           current.DefaultLanguage,
			"max_tool_iterations":        current.MaxToolIterations,
			"max_history_turns":          current.MaxHistoryTurns,
			"code_timeout_seconds":       current.CodeTimeoutSeconds,
			"schedule_idle_seconds":      current.ScheduleIdleSeconds,
			"schedule_model_seconds":     current.ScheduleModelSeconds,
			"schedule_script_seconds":    current.ScheduleScriptSeconds,
			"safety_guard_enabled":       current.SafetyGuardEnabled,
		}, nil
	}

	if args.SafetyGuardEnabled != nil {
		return nil, fmt.Errorf("change the safety guard directly in operator settings or with the Telegram /safety command")
	}
	if action == "update_embedding" {
		err := t.store.UpdateModelProviders(ctx, settings.ModelProviderUpdate{
			EmbeddingBaseURL: args.EmbeddingBaseURL, EmbeddingEnabled: args.EmbeddingEnabled,
			EmbeddingHistory: args.EmbeddingHistory, EmbeddingSkills: args.EmbeddingSkills, EmbeddingModel: args.EmbeddingModel,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to update embedding settings: %w", err)
		}
		saved := t.store.Get()
		return map[string]any{"status": "success", "applied_changes": map[string]any{
			"embedding_base_url": saved.EmbeddingBaseURL, "embedding_enabled": saved.EmbeddingEnabled,
			"embedding_history": saved.EmbeddingHistory, "embedding_skills": saved.EmbeddingSkills, "embedding_model": saved.EmbeddingModel,
		}}, nil
	}
	if action == "update_stt" {
		err := t.store.UpdateModelProviders(ctx, settings.ModelProviderUpdate{
			STTBaseURL: args.STTBaseURL, STTModel: args.STTModel, STTEnabled: args.STTEnabled,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to update speech-to-text settings: %w", err)
		}
		saved := t.store.Get()
		return map[string]any{"status": "success", "applied_changes": map[string]any{
			"stt_base_url": saved.STTBaseURL, "stt_model": saved.STTModel, "stt_enabled": saved.STTEnabled,
		}}, nil
	}
	if action == "update" {
		updated := current
		changes := make(map[string]any)

		if args.Model != nil && strings.TrimSpace(*args.Model) != "" {
			updated.RouterModel = strings.TrimSpace(*args.Model)
			changes["model"] = updated.RouterModel
		}
		if args.DefaultLanguage != nil {
			lang := strings.ToLower(strings.TrimSpace(*args.DefaultLanguage))
			if locale.Supported(lang) {
				updated.DefaultLanguage = lang
				changes["default_language"] = lang
			}
		}
		if args.MaxToolIterations != nil {
			if *args.MaxToolIterations < 0 {
				return nil, fmt.Errorf("max_tool_iterations must be nonnegative; use 0 for no limit")
			}
			updated.MaxToolIterations = *args.MaxToolIterations
			changes["max_tool_iterations"] = updated.MaxToolIterations
		}
		if args.MaxHistoryTurns != nil && *args.MaxHistoryTurns > 0 {
			updated.MaxHistoryTurns = *args.MaxHistoryTurns
			changes["max_history_turns"] = updated.MaxHistoryTurns
		}
		if args.CodeTimeoutSeconds != nil && *args.CodeTimeoutSeconds > 0 {
			updated.CodeTimeoutSeconds = *args.CodeTimeoutSeconds
			changes["code_timeout_seconds"] = updated.CodeTimeoutSeconds
		}
		for key, value := range map[string]*int{
			"schedule_idle_seconds":   args.ScheduleIdleSeconds,
			"schedule_model_seconds":  args.ScheduleModelSeconds,
			"schedule_script_seconds": args.ScheduleScriptSeconds,
		} {
			if value == nil {
				continue
			}
			if err := updated.ScheduleTimeouts.Set(key, strconv.Itoa(*value)); err != nil {
				return nil, err
			}
			changes[key] = *value
		}

		if len(changes) == 0 && (args.EmbeddingBaseURL != nil || args.EmbeddingEnabled != nil || args.EmbeddingModel != nil ||
			args.EmbeddingHistory != nil || args.EmbeddingSkills != nil || args.STTBaseURL != nil || args.STTEnabled != nil || args.STTModel != nil) {
			return nil, fmt.Errorf("use update_embedding or update_stt for provider settings")
		}
		if err := t.store.UpdateFromModel(ctx, updated); err != nil {
			return nil, fmt.Errorf("failed to persist settings update: %w", err)
		}

		return map[string]any{
			"status":          "success",
			"applied_changes": changes,
			"current_model":   updated.RouterModel,
			"language":        updated.DefaultLanguage,
		}, nil
	}

	return nil, fmt.Errorf("unsupported action %q, use 'get', 'update', 'update_embedding', or 'update_stt'", args.Action)
}
