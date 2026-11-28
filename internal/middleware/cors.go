package middleware

import (
	"github.com/onionj/lili-agent/envs"
	"log"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

// SetupCORS reads the allowed origins from the environment variable and returns the Gin CORS middleware.
func SetupCORS(env *envs.Env) gin.HandlerFunc {

	var allowedOrigins []string
	if env.CORSAllowedOrigins != "" {
		origins := strings.Split(env.CORSAllowedOrigins, ",")
		for _, origin := range origins {
			trimmedOrigin := strings.TrimSpace(origin)
			if trimmedOrigin != "" {
				allowedOrigins = append(allowedOrigins, trimmedOrigin)
			}
		}
	}

	if len(allowedOrigins) == 0 {
		log.Println("WARNING: CORS_ALLOWED_ORIGINS environment variable not set. Defaulting to allowing all origins (*).")
		allowedOrigins = []string{"*"}
	}

	config := cors.Config{
		AllowOrigins: allowedOrigins,
		AllowMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders: []string{
			"Origin",
			"Authorization",
			"Content-Type",
			"X-Requested-With",
			"Accept",
			"Client-Security-Token",
			"Accept-Encoding",
			"x-access-token"},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}

	return cors.New(config)
}
