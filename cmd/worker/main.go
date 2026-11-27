// Command worker runs background jobs: Skill jobs from the outbox table (fake Skills in wave 3) and a heartbeat;
// lead scans, AI calls and payment reconciliation are added in later waves (architecture §11).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	"github.com/sophat95/Video-editing-backend/internal/platform/db"
	"github.com/sophat95/Video-editing-backend/internal/platform/logger"
)

const (
	heartbeatEvery = 30 * time.Second
	pollEvery      = 2 * time.Second // outbox poll; jobs are short until real Skills arrive
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config", "error", err)
		os.Exit(1)
	}
	log := logger.New(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("db", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	rdb, err := cache.Open(ctx, cfg.RedisURL)
	if err != nil {
		log.Error("redis", "error", err)
		os.Exit(1)
	}
	defer rdb.Close()
	log.Info("worker started")
	runner := jobs.Runner{DB: pool, Log: log}
	poll := time.NewTicker(pollEvery)
	defer poll.Stop()
	beat := time.NewTicker(heartbeatEvery)
	defer beat.Stop()
	rdb.Set(ctx, cache.Prefix+"worker:heartbeat", time.Now().UTC().Format(time.RFC3339), 3*heartbeatEvery)
	for {
		select {
		case <-ctx.Done():
			log.Info("worker stopped")
			return
		case <-beat.C:
			rdb.Set(ctx, cache.Prefix+"worker:heartbeat", time.Now().UTC().Format(time.RFC3339), 3*heartbeatEvery)
		case <-poll.C:
			if n, err := runner.Drain(ctx); err != nil {
				log.Error("jobs", "error", err, "processed", n)
			}
		}
	}
}
