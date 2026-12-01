package middleware

import (
	"encoding/base64"
	"net"
	"strconv"
	"sync"

	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/jwtutil"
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

// Concurrent requests with the same expiring cookies share one rotation.
var refreshMu sync.Mutex

func Auth(users *database.UserManager, roles *database.RoleManager, cache *database.CacheManager, secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(string(types.ContextKeyAuthMethod), "jwt")
		if !AuthenticateCookies(c, users, roles, cache, secret) {
			response.Abort(c, types.ErrUnauthorized)
			return
		}
		c.Next()
	}
}

func AuthenticateCookies(c *gin.Context, users *database.UserManager, roles *database.RoleManager, cache *database.CacheManager, secret string) bool {
	ctx := c.Request.Context()
	for _, name := range []string{AccessTokenCookie, RefreshTokenCookie} {
		token, err := c.Cookie(CookieName(c, name))
		if err != nil {
			continue
		}
		claims, err := jwtutil.ValidateToken(secret, token)
		if err != nil {
			continue
		}
		refresh := name == RefreshTokenCookie
		if refresh && claims.TokenType != jwtutil.TokenTypeRefresh || !refresh && claims.TokenType != jwtutil.TokenTypeAccess {
			continue
		}
		if refresh {
			refreshMu.Lock()
			defer refreshMu.Unlock()
		}
		user, err := users.GetByID(ctx, claims.Subject)
		if err != nil || !user.IsActive {
			continue
		}
		if refresh {
			key := "rotation:" + claims.ID
			cached, err := cache.GetSession(ctx, key)
			if err == nil && cached != nil && users.HasLogin(ctx, user.ID, cached.RefreshToken, true) {
				SetTokenCookies(c, cached.Token, cached.RefreshToken)
			} else {
				if !users.HasLogin(ctx, user.ID, token, true) {
					continue
				}
				pair, err := NewSession(user.Username, user.Roles, roles.GetPermissionsForRoles(user.Roles), user.ID, secret)
				if err != nil || !users.RotateLogin(ctx, user.ID, token, pair) {
					continue
				}
				_ = cache.SetSession(ctx, key, pair, 5*time.Second)
				SetTokenCookies(c, pair.Token, pair.RefreshToken)
			}
		} else if !users.HasLogin(ctx, user.ID, token, false) {
			continue
		}
		c.Set(string(types.ContextKeyAuthInfo), &types.AuthInfo{UserID: user.ID, Username: user.Username, Roles: user.Roles, Permissions: roles.GetPermissionsForRoles(user.Roles)})
		c.Set(string(types.ContextKeyUserID), user.ID)
		c.Set("web_roles", user.Roles)
		return true
	}
	return false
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
		scope := suffix
		if _, port, err := net.SplitHostPort(c.Request.Host); err == nil {
			if n, err := strconv.ParseUint(port, 10, 16); err == nil {
				scope += "_port_" + strconv.FormatUint(n, 10)
			}
		}
		c.Set(cookieSuffixKey, scope)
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
