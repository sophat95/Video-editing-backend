// Package health serves GET /api/v1/health with db, redis and s3 checks (D1-01).
// The result is cached briefly so frequent probes (Docker, monitoring) cannot hammer the backends.
package health

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/internal/storage"
)

const cacheFor = 2 * time.Second

type result struct {
	code int
	body gin.H
	at   time.Time
}

type Handler struct {
	DB    *pgxpool.Pool
	Redis *redis.Client
	S3    *storage.Client

	mu   sync.Mutex
	last *result
}

func (h *Handler) Get(c *gin.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil || time.Since(h.last.at) > cacheFor {
		h.last = h.probe(c.Request.Context())
	}
	c.JSON(h.last.code, h.last.body)
}

func (h *Handler) probe(parent context.Context) *result {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	checks := map[string]string{
		"db":    status(h.DB.Ping(ctx)),
		"redis": status(h.Redis.Ping(ctx).Err()),
		"s3":    status(h.S3.Ping(ctx)),
	}
	code, overall := http.StatusOK, "ok"
	for _, v := range checks {
		if v != "ok" {
			code, overall = http.StatusServiceUnavailable, "degraded"
		}
	}
	now := time.Now()
	return &result{code: code, at: now, body: gin.H{"status": overall, "checks": checks, "time": now.UTC()}}
}

func status(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}
