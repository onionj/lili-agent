package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
)

// AuthHandler serves login and logout.
type AuthHandler struct {
	authService *services.AuthService
	logger      *logger.Logger
}

func NewAuthHandler(authService *services.AuthService, logger *logger.Logger) *AuthHandler {
	return &AuthHandler{authService: authService, logger: logger}
}

// @Summary User login
// @Tags auth
// @Accept json
// @Produce json
// @Param credentials body types.LoginRequest true "Username, password and captcha"
// @Success 200 {object} types.LoginResponseWrapper
// @Failure 400 {object} types.SwaggerResponse
// @Failure 401 {object} types.SwaggerResponse "wrong username or password"
// @Failure 403 {object} types.SwaggerResponse "inactive user"
// @Failure 422 {object} types.SwaggerResponse "wrong or expired captcha"
// @Failure 429 {object} types.SwaggerResponse
// @Router /auth/login [post]
func (h *AuthHandler) Login(c *gin.Context) {
	var req types.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, types.ErrBadRequest)
		return
	}
	user, session, apiErr := h.authService.Login(c.Request.Context(), req)
	if apiErr != nil {
		h.logger.Warn("login failed", map[string]any{"username": req.Username, "ip": c.ClientIP()})
		response.Error(c, apiErr)
		return
	}

	middleware.SetTokenCookies(c, session.Token, session.RefreshToken)
	c.Header("Cache-Control", "no-store")
	response.Success(c, http.StatusOK, types.LoginResponse{User: types.UserResponse{
		ID: user.ID, Username: user.Username, DisplayName: user.DisplayName, Roles: user.Roles}})
}

// @Summary Logout
// @Tags auth
// @Produce json
// @Success 200 {object} types.SwaggerResponse
// @Router /auth/logout [post]
func (h *AuthHandler) Logout(c *gin.Context) {
	for _, name := range []string{middleware.AccessTokenCookie, middleware.RefreshTokenCookie} {
		if tok, err := c.Cookie(middleware.CookieName(c, name)); err == nil && tok != "" {
			h.authService.Logout(c.Request.Context(), tok)
			break
		}
	}
	middleware.ClearTokenCookies(c)
	response.Success(c, http.StatusOK, gin.H{"message": "logged out"})
}

// RegisterRoutes registers /auth/login and /auth/logout.
func (h *AuthHandler) RegisterRoutes(parent *gin.RouterGroup) {
	g := parent.Group("/auth")
	g.POST("/login", h.Login)
	g.POST("/logout", h.Logout)
}
