// Command worker runs background jobs: Skill jobs from the outbox table (fake Skills for 02-06), lead scans
// (Skill 01, wave 4) on LEAD_SCAN_CRON or "Quét ngay", and a heartbeat. AI calls and payment reconciliation
// are added in later waves (architecture §11).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/lead"
	"github.com/sophat95/Video-editing-backend/internal/mail"
	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	"github.com/sophat95/Video-editing-backend/internal/platform/db"
	"github.com/sophat95/Video-editing-backend/internal/platform/logger"
	"github.com/sophat95/Video-editing-backend/internal/server"
	"github.com/sophat95/Video-editing-backend/internal/storage"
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
	s3c := storage.New(storage.Options{Endpoint: cfg.S3Endpoint, PublicEndpoint: cfg.S3PublicURL, Region: cfg.S3Region,
		AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey, Bucket: cfg.S3Bucket, ForcePathStyle: cfg.S3ForcePath, PresignTTL: cfg.S3PresignTTL})
	runner := jobs.Runner{DB: pool, Log: log, DBSkills: jobs.DBSkills(cfg.AgentSource, cfg.VisionMaxFrames)}
	aiStep := server.NewAIRunner(server.Deps{Cfg: cfg, Log: log, DB: pool}, s3c)
	if err := aiStep.Recover(ctx); err != nil {
		log.Error("skill_03 ai recover", "error", err)
	}
	if aiStep.Simulated {
		log.Warn("OPENAI_API_KEY empty: Skill 03 transcription and vision are simulated")
	}
	log.Info("agent skills source (03-04)", "mode", cfg.AgentSource)
	figStep := server.NewFigmaRunner(server.Deps{Cfg: cfg, Log: log, DB: pool})
	studioSvc := server.NewStudioService(server.Deps{Cfg: cfg, Log: log, DB: pool, S3: s3c})
	if err := figStep.Recover(ctx); err != nil {
		log.Error("skill_04 figma recover", "error", err)
	}
	if figStep.Fig == nil {
		log.Warn("FIGMA_TOKEN empty: Skill 04 cannot export Figma frames (E8 on Gate 4)")
	}
	var sender mail.Sender = mail.LogSender{Log: log}
	if cfg.SMTPHost != "" {
		sender = mail.SMTPSender{Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.MailFrom}
	} else {
		log.Warn("SMTP_HOST empty: dev mailbox, mail is written to this log and not sent")
	}
	outbox := mail.Outbox{DB: pool, Sender: sender, Log: log}
	deps := server.Deps{Cfg: cfg, Log: log, DB: pool, Redis: rdb}
	orders := server.NewOrderService(deps)
	if rec := server.NewReconciler(deps); rec != nil {
		rs := cron.New()
		if _, err := rs.AddFunc(cfg.PaymentReconcileCron, func() {
			if _, err := rec.Run(ctx); err != nil {
				log.Error("payment reconcile", "error", err)
			}
		}); err != nil {
			log.Error("PAYMENT_RECONCILE_CRON", "error", err)
			os.Exit(1)
		}
		rs.Start()
		defer rs.Stop()
		log.Info("payment reconcile scheduled", "cron", cfg.PaymentReconcileCron)
	} else {
		log.Warn("SEPAY_API_KEY empty: no payment reconcile, only the webhook")
	}
	leads := &lead.Service{DB: pool, Sources: lead.SourcesFromConfig(cfg), Scorer: lead.RuleScorer{}, Log: log}
	if err := leads.RecoverStale(ctx); err != nil {
		log.Error("lead recover", "error", err)
	}
	if cfg.LeadScanCron != "" {
		sched := cron.New()
		if _, err := sched.AddFunc(cfg.LeadScanCron, func() {
			if _, err := leads.QueueScan(ctx, "schedule"); err != nil {
				log.Warn("scheduled scan not queued", "error", err)
			}
		}); err != nil {
			log.Error("LEAD_SCAN_CRON", "error", err)
			os.Exit(1)
		}
		sched.Start()
		defer sched.Stop()
		log.Info("lead scan scheduled", "cron", cfg.LeadScanCron)
	}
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
			if _, err := aiStep.Drain(ctx); err != nil {
				log.Error("skill_03 ai step", "error", err)
			}
			if _, err := figStep.Drain(ctx); err != nil {
				log.Error("skill_04 figma step", "error", err)
			}
			if err := studioSvc.Tick(ctx, log); err != nil {
				log.Error("studio (skills 07-08)", "error", err)
			}
			if n, err := runner.Drain(ctx); err != nil {
				log.Error("jobs", "error", err, "processed", n)
			}
			if _, err := leads.RunNext(ctx); err != nil {
				log.Error("lead scan", "error", err)
			}
			if n, err := orders.ExpireDue(ctx); err != nil {
				log.Error("order expiry", "error", err)
			} else if n > 0 {
				log.Info("orders expired", "count", n)
			}
			if _, err := outbox.Drain(ctx); err != nil {
				log.Error("mail outbox", "error", err)
			}
		}
	}
}
