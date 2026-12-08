package handlers

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/web/templates"
)

var errSidebarQueryTooLong = errors.New("conversation search query is too long")

func (h *WebHandler) loadChatSidebar(c *gin.Context, active string) (agent.SessionSidebarPage, []agent.SessionSummary, error) {
	query := strings.TrimSpace(c.Query("q"))
	if utf8.RuneCountInString(query) > 160 {
		return agent.SessionSidebarPage{}, nil, errSidebarQueryTooLong
	}
	before := c.Query("before")
	hideTelegram := c.Query("hide_telegram") == "1"
	store := h.agent.GetSessionStore()
	page, err := store.SidebarPage(c.Request.Context(), query, before, hideTelegram)
	if err != nil || before != "" || query != "" {
		return page, nil, err
	}
	present := func(id string) bool {
		return slices.ContainsFunc(page.Sessions, func(s agent.SessionSummary) bool { return s.ID == id })
	}
	ids := []string{active}
	for _, id := range c.QueryArray("pins") {
		if len(ids) == 49 {
			break
		}
		if id != "" && len(id) <= 200 && (!hideTelegram || !strings.HasPrefix(id, "tg:")) {
			ids = append(ids, id)
		}
	}
	if hideTelegram && page.HasTelegram {
		telegramIDs, err := store.RecentTelegramSidebarIDs(c.Request.Context())
		if err != nil {
			return page, nil, err
		}
		ids = append(ids, telegramIDs...)
	}
	ids = slices.DeleteFunc(ids, present)
	extras, err := store.SidebarSessionsByID(c.Request.Context(), ids)
	return page, extras, err
}

func sidebarRevision(page agent.SessionSidebarPage, extras []agent.SessionSummary) string {
	data, _ := json.Marshal(page)
	extraData, _ := json.Marshal(extras)
	return fmt.Sprintf("%x", sha256.Sum256(append(data, extraData...)))
}

func writeSidebarPage(c *gin.Context, sessionID string, result gin.H, page agent.SessionSidebarPage, extras []agent.SessionSummary) error {
	var rows, extraRows bytes.Buffer
	if err := templates.ChatSessionRows(sessionID, page.Sessions, false).Render(c.Request.Context(), &rows); err != nil {
		return err
	}
	if err := templates.ChatSessionRows(sessionID, extras, true).Render(c.Request.Context(), &extraRows); err != nil {
		return err
	}
	result["sidebar_html"] = rows.String()
	result["sidebar_extra_html"] = extraRows.String()
	result["sidebar_next"] = page.Next
	result["sidebar_has_telegram"] = page.HasTelegram
	return nil
}

func (h *WebHandler) ChatSidebar(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sessionID := c.DefaultQuery("session_id", "web-default")
	page, extras, err := h.loadChatSidebar(c, sessionID)
	switch {
	case errors.Is(err, agent.ErrInvalidSidebarCursor), errors.Is(err, errSidebarQueryTooLong):
		c.Status(http.StatusBadRequest)
	case err != nil:
		c.Status(http.StatusServiceUnavailable)
	default:
		result := gin.H{"sidebar_revision": sidebarRevision(page, extras)}
		if err := writeSidebarPage(c, sessionID, result, page, extras); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, result)
	}
}
