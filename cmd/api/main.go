// Command api is the HTTP API (Gin). Routes: /api/v1/*, Swagger UI at /api/docs.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	"github.com/sophat95/Video-editing-backend/internal/platform/db"
	"github.com/sophat95/Video-editing-backend/internal/platform/logger"
	"github.com/sophat95/Video-editing-backend/internal/server"
	"github.com/sophat95/Video-editing-backend/internal/storage"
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
	if err := db.Migrate(pool); err != nil {
		log.Error("migrate", "error", err)
		os.Exit(1)
	}
	rdb, err := cache.Open(ctx, cfg.RedisURL)
	if err != nil {
		log.Error("redis", "error", err)
		os.Exit(1)
	}
	defer rdb.Close()
	s3c := storage.New(storage.Options{Endpoint: cfg.S3Endpoint, PublicEndpoint: cfg.S3PublicURL, Region: cfg.S3Region,
		AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey, Bucket: cfg.S3Bucket, ForcePathStyle: cfg.S3ForcePath, PresignTTL: cfg.S3PresignTTL})

	r := server.Router(server.Deps{Cfg: cfg, Log: log, DB: pool, Redis: rdb, S3: s3c})
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16}
	go func() {
		log.Info("api listening", "port", cfg.Port, "env", cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("listen", "error", err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	log.Info("api stopped")
}
