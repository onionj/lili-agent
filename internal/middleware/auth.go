package middleware

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/jwtutil"
	"github.com/onionj/lili-agent/pkg/logger"
)

// GetAuthInfo retrieves authenticated user information from the context.
func GetAuthInfo(c *gin.Context) (*types.AuthInfo, bool) {
	authInfo, exists := c.Get(string(types.ContextKeyAuthInfo))
	if !exists {
		return nil, false
	}
	info, ok := authInfo.(*types.AuthInfo)
	return info, ok
}

// refreshLockTTL is the duration of the lock during automatic refresh.
const refreshLockTTL = 5 * time.Second

// Auth authenticates with the JWT pair in HttpOnly cookies.
// The access token must match the session whitelisted in cache.
// When it is missing or expired but the refresh cookie still matches, a new pair is issued (rolling refresh).
func Auth(
	userManager *database.UserManager,
	roleManager *database.RoleManager,
	cache *database.CacheManager,
	log *logger.Logger,
	jwtSecret string) gin.HandlerFunc {

	return func(c *gin.Context) {
		c.Set(string(types.ContextKeyAuthMethod), "jwt")

		if accessToken, err := c.Cookie(CookieName(c, AccessTokenCookie)); err == nil && accessToken != "" {
			if handleBearerAuth(c, userManager, roleManager, cache, jwtSecret, accessToken) {
				c.Next()
				return
			}
			if c.IsAborted() {
				return
			}
		}
		if tryAutoRefresh(c, userManager, roleManager, cache, log, jwtSecret) {
			c.Next()
			return
		}
		if c.IsAborted() {
			return
		}

		response.Abort(c, types.ErrUnauthorized)
	}
}

// handleBearerAuth validates the access JWT against the cache whitelist, restoring from DB if cache was flushed on restart.
func handleBearerAuth(c *gin.Context, userManager *database.UserManager, roleManager *database.RoleManager, cache *database.CacheManager, jwtSecret, tokenStr string) bool {
	claims, err := jwtutil.ValidateAccessToken(jwtSecret, tokenStr)
	if err != nil {
		return false
	}
	ctx := c.Request.Context()
	session, err := cache.GetSession(ctx, claims.Subject)
	if err != nil || session == nil {
		// Session was lost (e.g. server was restarted). Recover session from persistent user database.
		if userManager != nil && roleManager != nil {
			user, uErr := userManager.GetByID(ctx, claims.Subject)
			if uErr == nil && user != nil && user.IsActive {
				recovered, sErr := NewSession(user.Username, user.Roles, roleManager.GetPermissionsForRoles(user.Roles), claims.Subject, jwtSecret)
				if sErr == nil {
					_ = cache.SetSession(ctx, claims.Subject, recovered, jwtutil.RefreshTokenTTL)
					setAuthFromSession(c, claims.Subject, recovered)
					return true
				}
			}
		}
		return false
	}
	// Constant-time comparison
	if subtle.ConstantTimeCompare([]byte(session.Token), []byte(tokenStr)) != 1 {
		return false
	}
	if !session.IsActive {
		response.Abort(c, types.NewAPIError(types.ErrPermissionError.HTTPStatus, types.CodeInactiveUser, nil))
		return false
	}
	setAuthFromSession(c, claims.Subject, session)
	return true
}

// tryAutoRefresh issues a new token pair from a valid refresh cookie.
func tryAutoRefresh(
	c *gin.Context,
	userManager *database.UserManager,
	roleManager *database.RoleManager,
	cache *database.CacheManager,
	log *logger.Logger,
	jwtSecret string) bool {

	refreshToken, err := c.Cookie(CookieName(c, RefreshTokenCookie))
	if err != nil || refreshToken == "" {
		return false
	}
	claims, err := jwtutil.ValidateRefreshToken(jwtSecret, refreshToken)
	if err != nil {
		return false
	}
	userID := claims.Subject
	ctx := c.Request.Context()

	session, err := cache.GetSession(ctx, userID)
	if err != nil || session == nil {
		// If session expired in cache on restart, recover directly from user database
		if userManager != nil && roleManager != nil {
			user, uErr := userManager.GetByID(ctx, userID)
			if uErr == nil && user != nil && user.IsActive {
				recovered, sErr := NewSession(user.Username, user.Roles, roleManager.GetPermissionsForRoles(user.Roles), userID, jwtSecret)
				if sErr == nil {
					_ = cache.SetSession(ctx, userID, recovered, jwtutil.RefreshTokenTTL)
					SetTokenCookies(c, recovered.Token, recovered.RefreshToken)
					setAuthFromSession(c, userID, recovered)
					return true
				}
			}
		}
		return false
	}
	if subtle.ConstantTimeCompare([]byte(session.RefreshToken), []byte(refreshToken)) != 1 {
		return false
	}

	lock, err := cache.AcquireLock(ctx, database.RefreshLockKey+userID, refreshLockTTL)
	if err != nil {
		if !errors.Is(err, database.ErrLockNotObtained) {
			log.Error("auto-refresh: failed to acquire lock", map[string]any{"error": err})
		}
		return false
	}
	defer func() { _ = cache.ReleaseLock(ctx, lock) }()

	// Re-read under lock
	session, err = cache.GetSession(ctx, userID)
	if err != nil || session == nil {
		return false
	}
	if session.RefreshToken != refreshToken {
		if _, err := jwtutil.ValidateAccessToken(jwtSecret, session.Token); err != nil {
			return false
		}
		setAuthFromSession(c, userID, session)
		SetTokenCookies(c, session.Token, session.RefreshToken)
		return true
	}

	// Reload the user
	user, err := userManager.GetByID(ctx, userID)
	if err != nil || !user.IsActive {
		_ = cache.DeleteSession(ctx, userID)
		return false
	}
	newSession, err := NewSession(user.Username, user.Roles, roleManager.GetPermissionsForRoles(user.Roles), userID, jwtSecret)
	if err != nil {
		log.Error("auto-refresh: failed to generate tokens", map[string]any{"error": err})
		return false
	}
	if err := cache.SetSession(ctx, userID, newSession, jwtutil.RefreshTokenTTL); err != nil {
		log.Error("auto-refresh: failed to store session", map[string]any{"error": err})
		return false
	}
	SetTokenCookies(c, newSession.Token, newSession.RefreshToken)
	setAuthFromSession(c, userID, newSession)
	return true
}

// NewSession generates a token pair and the session that whitelists it.
func NewSession(username string, roles []string, perms []types.Permission, userID, jwtSecret string) (*database.SessionData, error) {
	access, err := jwtutil.GenerateAccessToken(jwtSecret, userID)
	if err != nil {
		return nil, err
	}
	refresh, err := jwtutil.GenerateRefreshToken(jwtSecret, userID)
	if err != nil {
		return nil, err
	}
	permStrings := make([]string, len(perms))
	for i, p := range perms {
		permStrings[i] = string(p)
	}
	return &database.SessionData{
		Token:        access,
		RefreshToken: refresh,
		Username:     username,
		Roles:        roles,
		Permissions:  permStrings,
		IsActive:     true,
	}, nil
}

func setAuthFromSession(c *gin.Context, userID string, session *database.SessionData) {
	permissions := make([]types.Permission, len(session.Permissions))
	for i, p := range session.Permissions {
		permissions[i] = types.Permission(p)
	}
	c.Set(string(types.ContextKeyAuthInfo), &types.AuthInfo{
		UserID: userID, Username: session.Username, Roles: session.Roles, Permissions: permissions,
	})
	c.Set(string(types.ContextKeyUserID), userID)
}

// ── Cookies ─────────────────────────────────────────────────────────────────

const (
	AccessTokenCookie  = "access_token"
	RefreshTokenCookie = "refresh_token"
)

const (
	cookiePath      = "/"
	cookieSuffixKey = "lili.cookieSuffix"
	cookieSecureKey = "lili.cookieSecure"
)

// ConfigureCookies scopes cookies to this server even when several dashboards
// use the same hostname. Browsers share cookies across ports.
func ConfigureCookies(hostURL, instanceName string) gin.HandlerFunc {
	suffix := ""
	if instanceName != "" && instanceName != "default" {
		suffix = "_" + base64.RawURLEncoding.EncodeToString([]byte(instanceName))
	}
	secure := strings.HasPrefix(hostURL, "https://")
	return func(c *gin.Context) {
		c.Set(cookieSuffixKey, suffix)
		c.Set(cookieSecureKey, secure)
		c.Next()
	}
}

func CookieName(c *gin.Context, base string) string {
	return base + c.GetString(cookieSuffixKey)
}

func setTokenCookie(c *gin.Context, name, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: CookieName(c, name), Value: value, Path: cookiePath, MaxAge: maxAge,
		HttpOnly: true, Secure: c.GetBool(cookieSecureKey) || c.Request.TLS != nil, SameSite: http.SameSiteStrictMode,
	})
}

// SetTokenCookies sets the access and refresh tokens as HttpOnly cookies.
func SetTokenCookies(c *gin.Context, accessToken, refreshToken string) {
	setTokenCookie(c, AccessTokenCookie, accessToken, int(jwtutil.AccessTokenTTL.Seconds()))
	setTokenCookie(c, RefreshTokenCookie, refreshToken, int(jwtutil.RefreshTokenTTL.Seconds()))
}

// ClearTokenCookies removes the token cookies.
func ClearTokenCookies(c *gin.Context) {
	setTokenCookie(c, AccessTokenCookie, "", -1)
	setTokenCookie(c, RefreshTokenCookie, "", -1)
}

// RequirePermission is a middleware that checks if the user has a specific permission.
func RequirePermission(permissionToCheck types.Permission) gin.HandlerFunc {
	return func(c *gin.Context) {
		authInfo, exists := GetAuthInfo(c)
		if !exists {
			response.Abort(c, types.ErrUnauthorized)
			return
		}

		if !slices.Contains(authInfo.Permissions, permissionToCheck) {
			response.Abort(c, types.ErrPermissionError)
			return
		}

		c.Next()
	}
}
