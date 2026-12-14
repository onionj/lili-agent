package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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
	return "Read or update Lili's runtime settings. Import PinchTab or model credentials with import_credential so secret values stay out of tool arguments and replies. For Telegram not responding, inspect the effective allowlist first."
}

func (t *ManageSettingsTool) Parameters() map[string]any {
	keys := slices.Sorted(maps.Keys(modelSettingFields(&settings.Settings{})))
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string", "enum": []string{"get", "update", "import_credential"},
				"description": "Use get to read settings, update to apply explicit changes, or import_credential to read one credential from the deployment's private files.",
			},
			"credential": map[string]any{
				"type": "string", "enum": []string{"browser_token", "router_api_key", "embedding_api_key", "stt_api_key"},
				"description": "Only for import_credential. Import the named setting for the matching configured endpoint. Importing browser_token also enables the browser.",
			},
			"changes": map[string]any{
				"type":        "array",
				"description": "Required for update. Each item names one setting and its new value. Omit for get.",
				"items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"key", "value"},
					"properties": map[string]any{
						"key": map[string]any{"type": "string", "enum": keys},
						"value": map[string]any{
							"anyOf":       []map[string]string{{"type": "string"}, {"type": "integer"}, {"type": "boolean"}},
							"description": "Use a boolean for enabled and embedding source flags, an integer for limits and seconds, or a string for language, model, URL and the PinchTab browser token. Empty provider URL uses the chat router. Use http://127.0.0.1:11434/v1 for Ollama on the same host.",
						},
					},
				},
			},
		},
	}
}

type modelSettingChange struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

func (t *ManageSettingsTool) Execute(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if t.store == nil {
		return nil, fmt.Errorf("settings store is unavailable")
	}
	var args struct {
		Action     string               `json:"action"`
		Credential string               `json:"credential"`
		Changes    []modelSettingChange `json:"changes"`
	}
	if !json.Valid(rawArgs) {
		return nil, fmt.Errorf("invalid settings arguments")
	}
	decoder := json.NewDecoder(bytes.NewReader(rawArgs))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return nil, fmt.Errorf("invalid settings arguments: %w", err)
	}

	action := strings.ToLower(args.Action)
	if action == "import_credential" {
		if len(args.Changes) != 0 {
			return nil, fmt.Errorf("import_credential does not accept changes")
		}
		return t.importCredential(ctx, args.Credential)
	}
	if args.Credential != "" {
		return nil, fmt.Errorf("credential is only accepted by import_credential")
	}
	if action == "get" && len(args.Changes) != 0 {
		return nil, fmt.Errorf("get does not accept changes")
	}
	current := t.store.Get()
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
			"browser_enabled":            current.BrowserEnabled,
			"browser_idle_minutes":       current.BrowserIdleMinutes,
			"browser_url":                current.BrowserURL,
			"browser_token_set":          current.BrowserToken != "",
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

	if action != "update" {
		return nil, fmt.Errorf("unsupported action %q, use get, update or import_credential", args.Action)
	}
	if len(args.Changes) == 0 {
		return nil, fmt.Errorf("update requires a nonempty changes list")
	}
	for _, change := range args.Changes {
		if strings.HasPrefix(change.Key, "browser_") && ctx.Value(browserAccessKey{}) != true {
			return nil, fmt.Errorf("browser settings require an authorized interactive chat")
		}
	}
	applied := make(map[string]any, len(args.Changes))
	err := t.store.Patch(ctx, func(st *settings.Settings) error {
		return applyModelSettingChanges(st, args.Changes, applied)
	})
	if err != nil {
		return nil, fmt.Errorf("settings update failed: %w", err)
	}
	return map[string]any{"status": "success", "applied_changes": applied}, nil
}

// These fields are the only settings the agent can edit. Model provider keys stay operator-only.
func modelSettingFields(st *settings.Settings) map[string]any {
	return map[string]any{
		"model":                   &st.RouterModel,
		"default_language":        &st.DefaultLanguage,
		"max_tool_iterations":     &st.MaxToolIterations,
		"max_history_turns":       &st.MaxHistoryTurns,
		"code_timeout_seconds":    &st.CodeTimeoutSeconds,
		"schedule_idle_seconds":   &st.ScheduleIdleSeconds,
		"schedule_model_seconds":  &st.ScheduleModelSeconds,
		"schedule_script_seconds": &st.ScheduleScriptSeconds,
		"browser_url":             &st.BrowserURL,
		"browser_token":           &st.BrowserToken,
		"browser_enabled":         &st.BrowserEnabled,
		"browser_idle_minutes":    &st.BrowserIdleMinutes,
		"embedding_base_url":      &st.EmbeddingBaseURL,
		"embedding_model":         &st.EmbeddingModel,
		"embedding_enabled":       &st.EmbeddingEnabled,
		"embedding_history":       &st.EmbeddingHistory,
		"embedding_skills":        &st.EmbeddingSkills,
		"stt_base_url":            &st.STTBaseURL,
		"stt_model":               &st.STTModel,
		"stt_enabled":             &st.STTEnabled,
	}
}

func applyModelSettingChanges(st *settings.Settings, changes []modelSettingChange, applied map[string]any) error {
	before := *st
	fields := modelSettingFields(st)
	for _, change := range changes {
		field, ok := fields[change.Key]
		if !ok {
			return fmt.Errorf("setting %q cannot be changed through this tool", change.Key)
		}
		if _, duplicate := applied[change.Key]; duplicate {
			return fmt.Errorf("duplicate setting %q", change.Key)
		}
		if len(change.Value) == 0 || bytes.Equal(change.Value, []byte("null")) || json.Unmarshal(change.Value, field) != nil {
			return fmt.Errorf("invalid value for %q", change.Key)
		}
		switch value := field.(type) {
		case *string:
			*value = strings.TrimSpace(*value)
			if change.Key == "browser_token" {
				applied[change.Key] = *value != ""
			} else {
				applied[change.Key] = *value
			}
		case *int:
			applied[change.Key] = *value
		case *bool:
			applied[change.Key] = *value
		}
	}

	if _, ok := applied["browser_url"]; ok {
		requested := st.BrowserURL
		token := st.BrowserToken
		idle := st.BrowserIdleMinutes
		st.BrowserSettings = before.BrowserSettings
		st.BrowserIdleMinutes = idle
		if err := st.SetBrowserURL(requested); err != nil {
			return err
		}
		applied["browser_url"] = st.BrowserURL
		if _, ok := applied["browser_token"]; ok {
			st.BrowserToken = token
		}
		if enabled, ok := applied["browser_enabled"].(bool); ok {
			st.BrowserEnabled = enabled
		}
	}
	if tokenSet, ok := applied["browser_token"]; ok {
		delete(applied, "browser_token")
		applied["browser_token_set"] = tokenSet
	}
	if _, ok := applied["model"]; ok && st.RouterModel == "" {
		return fmt.Errorf("model must not be empty")
	}
	if _, ok := applied["default_language"]; ok {
		st.DefaultLanguage = strings.ToLower(st.DefaultLanguage)
		if !locale.Supported(st.DefaultLanguage) {
			return fmt.Errorf("unsupported default language")
		}
		applied["default_language"] = st.DefaultLanguage
	}
	if _, ok := applied["max_history_turns"]; ok && st.MaxHistoryTurns <= 0 {
		return fmt.Errorf("max_history_turns must be positive")
	}
	if _, ok := applied["code_timeout_seconds"]; ok && st.CodeTimeoutSeconds <= 0 {
		return fmt.Errorf("code_timeout_seconds must be positive")
	}

	if _, ok := applied["embedding_base_url"]; ok {
		if st.EmbeddingBaseURL != "" && !embedding.ValidBaseURL(st.EmbeddingBaseURL) {
			return settings.ErrEmbeddingURL
		}
		st.EmbeddingBaseURL = strings.TrimRight(st.EmbeddingBaseURL, "/")
		if st.EmbeddingBaseURL == "" || st.EmbeddingBaseURL != before.EmbeddingBaseURL {
			st.EmbeddingAPIKey = ""
		}
		applied["embedding_base_url"] = st.EmbeddingBaseURL
	}
	_, sttURLChanged := applied["stt_base_url"]
	_, sttModelChanged := applied["stt_model"]
	_, sttEnabledChanged := applied["stt_enabled"]
	if sttURLChanged {
		if st.STTBaseURL != "" && !embedding.ValidBaseURL(st.STTBaseURL) {
			return settings.ErrTranscriptionURL
		}
		st.STTBaseURL = strings.TrimRight(st.STTBaseURL, "/")
		if st.STTBaseURL == "" || st.STTBaseURL != strings.TrimRight(strings.TrimSpace(before.STTBaseURL), "/") {
			st.STTAPIKey = ""
		}
		applied["stt_base_url"] = st.STTBaseURL
	}
	if sttURLChanged || sttModelChanged || sttEnabledChanged {
		return st.ValidateTranscription()
	}
	return nil
}
