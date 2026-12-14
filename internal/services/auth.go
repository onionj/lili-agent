package services

import (
	"context"
	"slices"
	"strconv"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/internal/types"

	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/pkg/password"
)

// AuthService handles authentication (JWT pair in cookies, session stored in cache).
type AuthService struct {
	users   *database.UserManager
	roles   *database.RoleManager
	cache   *database.CacheManager
	captcha *CaptchaService
	logger  *logger.Logger
	env     *envs.Env
}

func NewAuthService(users *database.UserManager, roles *database.RoleManager, cache *database.CacheManager, captcha *CaptchaService, logger *logger.Logger, env *envs.Env) *AuthService {
	return &AuthService{users: users, roles: roles, cache: cache, captcha: captcha, logger: logger, env: env}
}

func loginFailKey(username string) string { return "login_fail:" + username }

// Login checks captcha, lockout, password and active flag, then opens a new session.
func (s *AuthService) Login(ctx context.Context, req types.LoginRequest) (*models.User, *database.SessionData, *types.APIError) {
	return s.login(ctx, req, false)
}

func (s *AuthService) LoginPanel(ctx context.Context, req types.LoginRequest) (*models.User, *database.SessionData, *types.APIError) {
	return s.login(ctx, req, true)
}

func (s *AuthService) login(ctx context.Context, req types.LoginRequest, panel bool) (*models.User, *database.SessionData, *types.APIError) {
	if !s.captcha.Verify(ctx, req.CaptchaID, req.CaptchaAnswer) {
		return nil, nil, types.ErrInvalidCaptcha
	}
	badLogin := types.NewAPIError(types.ErrUnauthorized.HTTPStatus, types.CodeIncorrectUsernameOrPassword, nil)

	failKey := loginFailKey(req.Username)
	if val, err := s.cache.Get(ctx, failKey); err == nil {
		if n, _ := strconv.Atoi(val); n >= types.LoginFailLimit {
			return nil, nil, types.ErrTooManyRequests
		}
	}
	countFail := func() {
		_, _ = s.cache.Incr(ctx, failKey, types.LoginFailWindow)
	}

	user, err := s.users.GetByUsername(ctx, req.Username)
	if err != nil {
		password.VerifyDummy(req.Password)
		countFail()
		return nil, nil, badLogin
	}
	if !password.Verify(req.Password, user.PasswordHash) || (panel && !slices.Contains(user.Roles, "admin")) {
		countFail()
		return nil, nil, badLogin
	}
	if !user.IsActive {
		return nil, nil, types.NewAPIError(types.ErrPermissionError.HTTPStatus, types.CodeInactiveUser, nil)
	}
	_ = s.cache.Del(ctx, failKey)

	session, err := middleware.NewSession(user.Username, user.Roles, s.roles.GetPermissionsForRoles(user.Roles), user.ID, s.env.JWTSecret)
	if err != nil {
		s.logger.Error("failed to generate tokens", map[string]any{"error": err})
		return nil, nil, types.ErrInternalError
	}
	if err := s.users.OpenLogin(ctx, user, session, s.env.MaxLoginSessions); err != nil {
		s.logger.Error("failed to store session", map[string]any{"error": err})
		return nil, nil, types.ErrInternalError
	}
	return user, session, nil
}

// Logout removes the session of whoever the token belongs to.
func (s *AuthService) Logout(ctx context.Context, tokenStr string) {
	if err := s.users.CloseLogin(ctx, tokenStr); err != nil {
		s.logger.Error("failed to close login", map[string]any{"error": err})
	}
}
