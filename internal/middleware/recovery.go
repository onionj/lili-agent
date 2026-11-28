package middleware

import (
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/gin-gonic/gin"
)

// Recovery returns a middleware that recovers from panics
func Recovery(log *logger.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if err := recover(); err != nil {
				// Get stack trace
				stack := string(debug.Stack())

				// Log the panic
				log.Error("panic recovered", map[string]any{
					"error":      fmt.Sprintf("%v", err),
					"stack":      stack,
					"method":     c.Request.Method,
					"path":       c.Request.URL.Path,
					"ip":         c.ClientIP(),
					"user_agent": c.Request.UserAgent(),
				})

				// Return error response
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
					"code": types.CodeInternalError,
					"msg":  types.GetMessage(types.CodeInternalError),
				})
			}
		}()

		c.Next()
	}
}
