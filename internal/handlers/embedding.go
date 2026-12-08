package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/embedding"
	"github.com/onionj/lili-agent/internal/locale"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/pkg/llm"
	"github.com/onionj/lili-agent/web/templates"
)

func applyEmbeddingForm(c *gin.Context, st *settings.Settings) {
	value, provided := c.GetPostForm("embedding_base_url")
	if !provided {
		return
	}
	next := strings.TrimRight(strings.TrimSpace(value), "/")
	if next != st.EmbeddingBaseURL || next == "" || c.PostForm("clear_embedding_api_key") == "true" {
		st.EmbeddingAPIKey = ""
	}
	st.EmbeddingBaseURL = next
	if key := strings.TrimSpace(c.PostForm("embedding_api_key")); next != "" && key != "" {
		st.EmbeddingAPIKey = key
	}
}

func (h *WebHandler) draftEmbeddingConnection(c *gin.Context) (string, string) {
	var st settings.Settings
	if h.settingsStore != nil {
		st = h.settingsStore.Get()
	} else if h.env != nil {
		st.ApplyEmbeddingDefaults(h.env)
		st.RouterBaseURL, st.RouterAPIKey = h.env.RouterBaseURL, h.env.RouterAPIKey
	}
	applyEmbeddingForm(c, &st)
	if raw, ok := c.GetPostForm("router_base_url"); ok {
		base := strings.TrimRight(strings.TrimSpace(raw), "/")
		if base != strings.TrimRight(st.RouterBaseURL, "/") {
			st.RouterAPIKey = ""
		}
		st.RouterBaseURL = base
	}
	if key := strings.TrimSpace(c.PostForm("router_api_key")); key != "" {
		st.RouterAPIKey = key
	}
	return st.EmbeddingConnection()
}

func (h *WebHandler) settingsEmbeddingModels(c *gin.Context) {
	base, key := h.draftEmbeddingConnection(c)
	if !embedding.ValidBaseURL(base) {
		renderTempl(c, http.StatusOK, templates.ModelCatalog(nil, true))
		return
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	models, err := llm.NewRouterClient(base, key, "", client).ListEmbeddingModels(c.Request.Context())
	renderTempl(c, http.StatusOK, templates.ModelCatalog(models, err != nil))
}

func (h *WebHandler) settingsEmbeddingTest(c *gin.Context) {
	base, key := h.draftEmbeddingConnection(c)
	model := strings.TrimSpace(c.PostForm("embedding_model"))
	result := func(msg *locale.Message, value int, success bool) {
		renderTempl(c, http.StatusOK, templates.EmbeddingTestResult(model, msg, value, success))
	}
	if model == "" {
		result(locale.SettingsChooseEmbeddingModel, 0, false)
		return
	}
	client := embedding.Client{BaseURL: base, Key: key, Model: model}
	if err := client.Validate(); err != nil {
		result(locale.SettingsChooseAnApiConnectionFirst, 0, false)
		return
	}
	var observe embedding.UsageObserver
	if h.agent != nil {
		observe = h.agent.GetTokenTracker().EmbeddingObserver(h.logger)
	}
	dimensions, err := client.Probe(c.Request.Context(), observe)
	var status embedding.HTTPStatusError
	switch {
	case err == nil:
		result(locale.SettingsEmbeddingTestSucceeded, dimensions, true)
	case errors.As(err, &status):
		if status.Status == http.StatusTooManyRequests {
			result(locale.SettingsEmbeddingRateLimited, 0, false)
		} else {
			result(locale.SettingsEmbeddingTestHTTP, status.Status, false)
		}
	default:
		result(locale.SettingsEmbeddingTestFailed, 0, false)
	}
}

func (h *WebHandler) SetEmbeddingService(service *embedding.Service) {
	h.embeddingService = service
}

func (h *WebHandler) settingsEmbeddingStatus(c *gin.Context) {
	var status embedding.IndexStatus
	if h.embeddingService != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		status = h.embeddingService.IndexStatus(ctx)
	}
	c.Header("Cache-Control", "no-store")
	renderTempl(c, http.StatusOK, templates.EmbeddingIndexStatus(status))
}
