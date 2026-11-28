package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/pkg/logger"
)

// CaptchaHandler handles captcha image challenges
type CaptchaHandler struct {
	captchaService *services.CaptchaService
	logger         *logger.Logger
}

func NewCaptchaHandler(captchaService *services.CaptchaService, logger *logger.Logger) *CaptchaHandler {
	return &CaptchaHandler{captchaService: captchaService, logger: logger}
}

// GetCaptcha generates a new captcha
func (h *CaptchaHandler) GetCaptcha(c *gin.Context) {
	resp, apiErr := h.captchaService.New(c.Request.Context())
	if apiErr != nil {
		response.Error(c, apiErr)
		return
	}
	response.Success(c, http.StatusOK, resp)
}

func (h *CaptchaHandler) RegisterRoutes(parent *gin.RouterGroup) {
	parent.GET("/captcha", h.GetCaptcha)
}
