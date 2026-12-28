package api

import (
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"sub2-hub/internal/config"
	"sub2-hub/internal/crypto"
)

// SafeAccessLogger logs HTTP requests using ONLY the URL path (never RawQuery or auth headers)
// so short-lived embed_token query params and credentials never leak into access logs (P0-02).
func SafeAccessLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		reqPath := c.Request.URL.Path
		method := c.Request.Method
		c.Next()
		status := c.Writer.Status()
		latency := time.Since(start).Round(time.Millisecond)
		if reqPath == "/healthz" || reqPath == "/readyz" {
			return
		}
		log.Printf("[http] %d | %8s | %s | %s %s", status, latency, c.ClientIP(), method, reqPath)
	}
}

func SecurityHeadersMiddleware(cfg *config.Config) gin.HandlerFunc {
	frameAncestors := strings.TrimSpace(cfg.AllowedFrameAncestors)
	if frameAncestors == "" {
		frameAncestors = "'self'"
	}
	csp := "frame-ancestors " + frameAncestors

	return func(c *gin.Context) {
		c.Header("Content-Security-Policy", csp)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

func CORSMiddleware(allowedOrigins []string) gin.HandlerFunc {
	allowAll := len(allowedOrigins) == 0
	originSet := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		if o == "*" {
			allowAll = true
		}
		originSet[o] = struct{}{}
	}

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			if allowAll {
				c.Header("Access-Control-Allow-Origin", origin)
				c.Header("Vary", "Origin")
			} else if _, ok := originSet[origin]; ok {
				c.Header("Access-Control-Allow-Origin", origin)
				c.Header("Vary", "Origin")
			}
			c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Embed-Token")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// AdminAuthMiddleware validates Bearer token in constant time.
func AdminAuthMiddleware(adminToken string) gin.HandlerFunc {
	expected := []byte(adminToken)
	return func(c *gin.Context) {
		auth := strings.TrimSpace(c.GetHeader("Authorization"))
		token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if token == "" || subtle.ConstantTimeCompare([]byte(token), expected) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "unauthorized: invalid admin token",
			})
			return
		}
		c.Next()
	}
}

// EmbedTokenMiddleware verifies short-lived HMAC embed_token if supplied (never rejects public preview when empty unless required).
func EmbedTokenMiddleware(embedSecret string, required bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		token := strings.TrimSpace(c.Query("embed_token"))
		if token == "" {
			token = strings.TrimSpace(c.GetHeader("X-Embed-Token"))
		}
		if token == "" {
			if required {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing embed_token"})
				return
			}
			c.Next()
			return
		}
		claims, err := crypto.VerifyEmbedToken(embedSecret, token, time.Now().UTC())
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
			return
		}
		c.Set("embed_claims", claims)
		c.Next()
	}
}
