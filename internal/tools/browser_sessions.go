package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/onionj/lili-agent/internal/browser"
	"github.com/onionj/lili-agent/internal/scheduler"
)

type BrowserSessionsTool struct{ Client *browser.Client }

func (t BrowserSessionsTool) Enabled() bool { return t.Client.Enabled() }
func (BrowserSessionsTool) Name() string    { return "browser_sessions" }
func (BrowserSessionsTool) Description() string {
	return "List active browsers across chats and schedules. Use set_idle with browser_id and idle_minutes (0 keeps it open, omit idle_minutes to restore the default). This applies to the selected live browser only. Terminate a specific browser when the operator asks to close it. Use its browser_id from list. This preserves saved sign-ins. List also reports disk usage by chat. Close the browser before clearing the personal profile with clear_session. Manage shared site data and profile assignments in the admin panel."
}
func (BrowserSessionsTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"action"}, "properties": map[string]any{
		"action":       map[string]any{"type": "string", "enum": []string{"list", "terminate", "clear_session", "set_idle"}},
		"session":      map[string]any{"type": "string", "description": "Chat ID from list when clearing saved data."},
		"idle_minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": 525600},
		"browser_id":   map[string]any{"type": "string", "description": "Required for terminate."},
	}}
}
func (t BrowserSessionsTool) Execute(ctx context.Context, raw json.RawMessage) (any, error) {
	if ctx.Value(browserAccessKey{}) != true || scheduler.RunContextFrom(ctx).JobID != "" {
		return nil, errors.New("browser management requires an authorized interactive chat")
	}
	var args struct {
		IdleMinutes *int   `json:"idle_minutes"`
		Session     string `json:"session"`
		Site        string `json:"site"`
		Action      string `json:"action"`
		BrowserID   string `json:"browser_id"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !json.Valid(raw) || d.Decode(&args) != nil {
		return nil, errors.New("invalid browser management arguments")
	}
	if args.Action != "set_idle" && args.IdleMinutes != nil {
		return nil, errors.New("idle_minutes only applies to set_idle")
	}
	switch args.Action {
	case "set_idle":
		if args.Session != "" || args.Site != "" || args.BrowserID == "" {
			return nil, errors.New("set_idle requires browser_id and optional idle_minutes")
		}
		if err := t.Client.SetSessionIdleMinutes(ctx, args.BrowserID, args.IdleMinutes); err != nil {
			return nil, err
		}
		return "Browser idle timeout updated.", nil
	case "list":
		if args.Session != "" || args.Site != "" || args.BrowserID != "" {
			return nil, errors.New("list takes no selector")
		}
		inv, err := t.Client.ListSessions(ctx)
		// Access grants and shared site storage are managed only in the panel.
		inv.Profiles, inv.ProfileRevision = nil, 0
		inv.Storage = slices.DeleteFunc(inv.Storage, func(s browser.StoredSession) bool { return !browser.ValidChatSession(s.Session) })
		return inv, err
	case "clear_site", "clear_session":
		if args.BrowserID != "" {
			return nil, errors.New("use a chat session to clear site data")
		}
		if err := t.Client.ClearStorage(ctx, args.Action, args.Session, args.Site); err != nil {
			return nil, err
		}
		return "Site data cleared.", nil
	case "terminate":
		if args.Session != "" || args.Site != "" {
			return nil, errors.New("terminate takes only browser_id")
		}
		if err := t.Client.Terminate(ctx, args.BrowserID); err != nil {
			return nil, err
		}
		return "Browser closed.", nil
	}
	return nil, errors.New("unknown browser management action")
}
