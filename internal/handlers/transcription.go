package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/web/templates"
)

func (h *WebHandler) settingsTranscriptionModels(c *gin.Context) {
	conn := h.transcriptionSettings()
	conn.STTEnabled = true
	models, err := conn.Transcriber().ListTranscriptionModels(c.Request.Context())
	renderTempl(c, http.StatusOK, templates.TranscriptionCatalog(models.Suggested, models.Other, err != nil))
}

func (h *WebHandler) transcriptionSettings() settings.Settings {
	if h.settingsStore != nil {
		return h.settingsStore.Get()
	}
	return settings.TranscriptionDefaults(h.env)
}

func (h *WebHandler) settingsTranscriptionTest(c *gin.Context) {
	conn := h.transcriptionSettings()
	conn.STTEnabled = true
	conn.STTModel = strings.TrimSpace(c.PostForm("stt_model"))
	normalize := func(value string) string { return strings.TrimRight(strings.TrimSpace(value), "/") }
	routerURL, hasRouterURL := c.GetPostForm("router_base_url")
	sttURL, hasSTTURL := c.GetPostForm("stt_base_url")
	if (hasSTTURL && normalize(sttURL) != normalize(conn.STTBaseURL)) ||
		(conn.STTBaseURL == "" && hasRouterURL && normalize(routerURL) != normalize(conn.RouterBaseURL)) {
		renderTempl(c, http.StatusOK, templates.TranscriptionTestResult("save", ""))
		return
	}
	if err := conn.ValidateTranscription(); err != nil {
		code := "connection"
		if errors.Is(err, settings.ErrTranscriptionModel) {
			code = "model"
		}
		renderTempl(c, http.StatusOK, templates.TranscriptionTestResult(code, ""))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	transcriber := conn.Transcriber()
	if err := transcriber.TestTranscription(ctx); err != nil {
		renderTempl(c, http.StatusOK, templates.TranscriptionTestResult("failure", err.Error()))
		return
	}
	renderTempl(c, http.StatusOK, templates.TranscriptionTestResult("success", transcriber.Model))
}
