package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/response"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/onionj/lili-agent/pkg/ratelimit"
)

// SetupRateLimit sets up rate limiting middleware for Gin routes using in-memory cache.
func SetupRateLimit(logger *logger.Logger, cache *database.CacheManager, SubPath string, configs map[string][]ratelimit.Limit) gin.HandlerFunc {
	rl := ratelimit.New(cache)

	return func(c *gin.Context) {
		path := strings.TrimPrefix(c.FullPath(), SubPath)
		if limits, ok := configs[c.Request.Method+":"+path]; ok {
			if rl.IsAnyLimited(c.Request.Context(), c.ClientIP(), limits) {
				logger.Warn("Rate limit exceeded", map[string]any{
					"path":           path,
					"method":         c.Request.Method,
					"content_length": c.Request.ContentLength,
					"client_ip":      c.ClientIP(),
					"user_agent":     c.Request.UserAgent(),
				})
				response.Abort(c, types.ErrTooManyRequests)
				return
			}
		}
		c.Next()
	}
}
