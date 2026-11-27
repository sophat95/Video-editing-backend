// Package middleware holds the Gin chain from architecture §6:
// request-id → recover → logger → security headers → CORS → rate limit → (auth per route group).
package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

const RequestIDKey = "request_id"

func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if id == "" || len(id) > 64 {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		c.Set(RequestIDKey, id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func Recover(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				log.Error("panic", "request_id", c.GetString(RequestIDKey), "panic", fmt.Sprint(r))
				httpx.Abort(c, httpx.ErrInternal)
			}
		}()
		c.Next()
	}
}

// Logger never logs headers or bodies, so tokens and passwords stay out of the logs.
func Logger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		attrs := []any{"request_id", c.GetString(RequestIDKey), "method", c.Request.Method,
			"path", c.FullPath(), "status", c.Writer.Status(), "duration_ms", time.Since(start).Milliseconds(), "ip", c.ClientIP()}
		if len(c.Errors) > 0 {
			attrs = append(attrs, "error", c.Errors.String())
			log.Error("request", attrs...)
			return
		}
		log.Info("request", attrs...)
	}
}

func SecurityHeaders(production bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(c.Request.URL.Path, "/api/docs") {
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		}
		if production {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

// CORS is only needed when the web app is served from a different origin than /api.
func CORS(origins []string) gin.HandlerFunc {
	if len(origins) == 0 {
		return func(c *gin.Context) { c.Next() }
	}
	return cors.New(cors.Config{
		AllowOrigins:     origins,
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Authorization", "Content-Type", "X-Request-ID"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	})
}

// RateLimit is a fixed-window limit per client IP stored in Redis, so it survives restarts.
func RateLimit(rdb *redis.Client, name string, limit int, window time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		ok, retry, err := Allow(c, rdb, fmt.Sprintf("%srate_limit:%s:ip:%s", cache.Prefix, name, c.ClientIP()), limit, window)
		if err != nil {
			c.Next() // fail open on Redis errors; health check reports Redis down
			return
		}
		if !ok {
			httpx.Abort(c, httpx.RateLimited(retry))
			return
		}
		c.Next()
	}
}

// Allow increments a counter and reports whether it is still within limit.
func Allow(c *gin.Context, rdb *redis.Client, key string, limit int, window time.Duration) (bool, int, error) {
	ctx := c.Request.Context()
	n, err := rdb.Incr(ctx, key).Result()
	if err != nil {
		return true, 0, err
	}
	if n == 1 {
		rdb.Expire(ctx, key, window)
	}
	if n > int64(limit) {
		ttl, _ := rdb.TTL(ctx, key).Result()
		return false, int(ttl.Seconds()) + 1, nil
	}
	return true, 0, nil
}

func NotFound(c *gin.Context) {
	httpx.Abort(c, httpx.New(http.StatusNotFound, "NOT_FOUND", "Không tìm thấy."))
}
