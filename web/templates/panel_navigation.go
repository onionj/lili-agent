package templates

import (
	"context"
	"net/url"

	"github.com/a-h/templ"
)

const PanelChatSessionKey ctxKey = "panel_chat_session"
const PanelChatSessionParam = "chat_session"

func settingsFromChatURL(sessionID string) templ.SafeURL {
	if sessionID == "web-default" {
		sessionID = ""
	}
	return panelURLForSession("/settings", sessionID, "")
}

func panelURL(ctx context.Context, path string, lang string) templ.SafeURL {
	sessionID, _ := ctx.Value(PanelChatSessionKey).(string)
	return panelURLForSession(path, sessionID, lang)
}

func panelURLForSession(path, sessionID, lang string) templ.SafeURL {
	query := url.Values{}
	if sessionID != "" {
		query.Set(PanelChatSessionParam, sessionID)
	}
	if lang != "" {
		query.Set("lang", lang)
	}
	return templ.SafeURL((&url.URL{Path: path, RawQuery: query.Encode()}).String())
}

func promptSessionURL(ctx context.Context, sessionID string) templ.SafeURL {
	query := panelParams(ctx)
	query.Set("session_id", sessionID)
	return templ.SafeURL("/prompt?" + query.Encode())
}

func panelParams(ctx context.Context) url.Values {
	chatID, _ := ctx.Value(PanelChatSessionKey).(string)
	query := url.Values{}
	if chatID != "" {
		query.Set(PanelChatSessionParam, chatID)
	}
	return query
}

func panelChatURL(ctx context.Context) templ.SafeURL {
	sessionID, _ := ctx.Value(PanelChatSessionKey).(string)
	if sessionID == "" || sessionID == "web-default" {
		return "/chat"
	}
	return templ.SafeURL("/chat?" + url.Values{"session_id": {sessionID}}.Encode())
}
