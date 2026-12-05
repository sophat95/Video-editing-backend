// Package server wires the Gin router so cmd/api and the integration tests use the same chain.
package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/api"
	"github.com/sophat95/Video-editing-backend/internal/agent"
	"github.com/sophat95/Video-editing-backend/internal/ai"
	"github.com/sophat95/Video-editing-backend/internal/assets"
	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/catalog"
	"github.com/sophat95/Video-editing-backend/internal/customer"
	"github.com/sophat95/Video-editing-backend/internal/direction"
	"github.com/sophat95/Video-editing-backend/internal/health"
	"github.com/sophat95/Video-editing-backend/internal/lead"
	"github.com/sophat95/Video-editing-backend/internal/order"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	mw "github.com/sophat95/Video-editing-backend/internal/platform/middleware"
	"github.com/sophat95/Video-editing-backend/internal/pricing"
	"github.com/sophat95/Video-editing-backend/internal/project"
	"github.com/sophat95/Video-editing-backend/internal/storage"
	"github.com/sophat95/Video-editing-backend/internal/studio"
)

type Deps struct {
	Cfg   config.Config
	Log   *slog.Logger
	DB    *pgxpool.Pool
	Redis *redis.Client
	S3    *storage.Client
	// Store overrides S3 as the artifact store (tests use an in-memory store).
	Store project.ObjectStore
	// Products overrides the products bucket (tests use an in-memory store).
	Products catalog.Store
	// AgentStore overrides the artifacts bucket for agent uploads (tests).
	AgentStore agent.Store
	// PaymentSource overrides the SePay API for the reconcile job (tests).
	PaymentSource order.Source
	// LeadSources overrides the sources built from Cfg (tests).
	LeadSources []lead.Source
}

func NewAuthService(d Deps) *auth.Service {
	return &auth.Service{Repo: auth.Repo{DB: d.DB}, Redis: d.Redis, Log: d.Log, EncKey: d.Cfg.TOTPEncKey, RefreshTTL: d.Cfg.RefreshExpires,
		Signer: auth.Signer{Secret: d.Cfg.JWTSecret, Issuer: d.Cfg.AppURL, TTL: d.Cfg.JWTExpiresIn}}
}

// NewProjectService wires the artifact store (a nil *storage.Client must stay a nil interface).
func NewProjectService(d Deps) *project.Service {
	svc := &project.Service{DB: d.DB}
	if d.Store != nil {
		svc.Store = d.Store
	} else if d.S3 != nil {
		svc.Store = d.S3
	}
	return svc
}

// NewCatalogService uses the private products bucket (S3_BUCKET_PRODUCTS).
func NewCatalogService(d Deps) *catalog.Service {
	svc := &catalog.Service{DB: d.DB}
	if d.Products != nil {
		svc.Store = d.Products
	} else if d.S3 != nil {
		svc.Store = d.S3.ForBucket(d.Cfg.S3BucketProduct)
	}
	return svc
}

// NewCustomerService signs buyer sessions with the same secret and issuer as the admin, under its own audience.
func NewCustomerService(d Deps) *customer.Service {
	ttl := d.Cfg.ShopTokenTTL
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	return &customer.Service{DB: d.DB, Redis: d.Redis, Signer: auth.Signer{Secret: d.Cfg.JWTSecret, Issuer: d.Cfg.AppURL},
		TTL: ttl, Pepper: d.Cfg.JWTSecret}
}

// NewAgentService: agent uploads go to the artifacts bucket (S3_BUCKET_ARTIFACTS).
func NewAgentService(d Deps) *agent.Service {
	svc := &agent.Service{DB: d.DB}
	if d.AgentStore != nil {
		svc.Store = d.AgentStore
	} else if d.S3 != nil {
		svc.Store = d.S3
	}
	return svc
}

// NewStudioService (Skills 07-08): reads agent uploads from the artifacts bucket, puts approved .zip files in the
// products bucket and creates the catalog product as a draft.
func NewStudioService(d Deps) *studio.Service {
	svc := &studio.Service{DB: d.DB, Catalog: NewCatalogService(d), Mode: d.Cfg.AgentSource, ShopURL: d.Cfg.ShopURL}
	if svc.ShopURL == "" {
		svc.ShopURL = "http://localhost:3000"
	}
	if a, ok := d.AgentStore.(studio.Artifacts); ok {
		svc.Artifacts = a
	} else if d.S3 != nil {
		svc.Artifacts = d.S3
	}
	if p, ok := d.Products.(studio.Products); ok {
		svc.Products = p
	} else if d.S3 != nil {
		svc.Products = d.S3.ForBucket(d.Cfg.S3BucketProduct)
	}
	return svc
}

// NewFigmaRunner is the worker's Skill 04 Figma step; without FIGMA_TOKEN every UI Motion job gets E8.
func NewFigmaRunner(d Deps) assets.FigmaRunner {
	r := assets.FigmaRunner{DB: d.DB, Log: d.Log}
	if d.Cfg.FigmaToken != "" {
		r.Fig = assets.Figma{Token: d.Cfg.FigmaToken}
	}
	return r
}

// NewAIRunner is the worker's Skill 03 AI step: OpenAI with the server key, or the fake clients without one.
func NewAIRunner(d Deps, files direction.Files) direction.AIRunner {
	r := direction.AIRunner{DB: d.DB, Files: files, MaxFrames: d.Cfg.VisionMaxFrames, MaxAudio: 25 << 20, Log: d.Log}
	if d.Cfg.OpenAIKey != "" {
		o := ai.OpenAI{Key: d.Cfg.OpenAIKey, TranscribeModel: d.Cfg.OpenAITranscribe, VisionModel: d.Cfg.OpenAIVision, Language: d.Cfg.OpenAILanguage}
		r.Transcribe, r.Describe = o, o
	} else {
		r.Transcribe, r.Describe, r.Simulated = ai.Fake{}, ai.Fake{}, true
	}
	return r
}

// NewOrderService is shared by the API (orders, webhook) and the worker (expiry, reconcile).
func NewOrderService(d Deps) *order.Service {
	ttl := d.Cfg.OrderTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	shopURL := d.Cfg.ShopURL
	if shopURL == "" {
		shopURL = "http://localhost:3000"
	}
	svc := &order.Service{DB: d.DB, TTL: ttl, ShopURL: shopURL, DownloadTTL: d.Cfg.DownloadTTL,
		Bank: order.Bank{Code: d.Cfg.SepayBankCode, AccountNo: d.Cfg.SepayAccountNo, AccountName: d.Cfg.SepayAccountName}}
	if f, ok := d.Products.(order.DownloadStore); ok {
		svc.Files = f
	} else if d.S3 != nil {
		svc.Files = d.S3.ForBucket(d.Cfg.S3BucketProduct)
	}
	return svc
}

// NewReconciler reads the SePay API when SEPAY_API_KEY is set; nil otherwise (only the webhook then).
func NewReconciler(d Deps) *order.Reconciler {
	src := d.PaymentSource
	if src == nil && d.Cfg.SepayAPIKey != "" {
		src = order.SepayAPI{BaseURL: d.Cfg.SepayAPIURL, Key: d.Cfg.SepayAPIKey, AccountNo: d.Cfg.SepayAccountNo}
	}
	if src == nil {
		return nil
	}
	return &order.Reconciler{Svc: NewOrderService(d), Source: src, Log: d.Log}
}

// NewLeadService is shared by the API (paste, "Quét ngay", Gate 1 decision) and the worker (scans).
func NewLeadService(d Deps) *lead.Service {
	src := d.LeadSources
	if src == nil {
		src = lead.SourcesFromConfig(d.Cfg)
	}
	return &lead.Service{DB: d.DB, Sources: src, Scorer: lead.RuleScorer{}, Log: d.Log}
}

func Router(d Deps) *gin.Engine {
	if d.Cfg.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	_ = r.SetTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"})
	r.Use(mw.RequestID(), mw.Recover(d.Log), mw.Logger(d.Log), mw.SecurityHeaders(d.Cfg.IsProduction()), mw.CORS(d.Cfg.CORSOrigins))

	// Health stays outside the per-IP limit (probes must never get 429); it caches its result instead.
	hh := &health.Handler{DB: d.DB, Redis: d.Redis, S3: d.S3}
	r.GET("/api/v1/health", hh.Get)

	v1 := r.Group("/api/v1", mw.RateLimit(d.Redis, "api", 600, time.Minute))
	ah := auth.Handler{Svc: NewAuthService(d), Production: d.Cfg.IsProduction()}
	ah.Routes(v1, mw.RateLimit(d.Redis, "auth", 60, time.Minute))

	ceo := v1.Group("", ah.RequireAuth(), auth.RequireMFA(), mw.Idempotency(d.Redis, func(c *gin.Context) string { return auth.Current(c).Subject }))
	project.Handler{Svc: NewProjectService(d)}.Routes(ceo, ah.RequireFresh())
	ph := pricing.Handler{Svc: &pricing.Service{DB: d.DB}}
	ph.Routes(ceo)
	ph.PublicRoutes(v1)
	direction.Handler{Svc: &direction.Service{DB: d.DB}}.Routes(ceo)
	studio.Handler{Svc: NewStudioService(d)}.Routes(ceo, ah.RequireFresh(), func(c *gin.Context) studio.Actor {
		uid, _ := uuid.Parse(auth.Current(c).Subject)
		return studio.Actor{UserID: uid, IP: c.ClientIP()}
	})
	lead.Handler{Svc: NewLeadService(d)}.Routes(ceo, ah.RequireFresh())
	ch := catalog.Handler{Svc: NewCatalogService(d)}
	ch.AdminRoutes(ceo)
	ch.PublicRoutes(v1)
	// Shop buyers (aud=cao-shop): OTP sign-in limited per IP on top of the per-email limits in the service.
	cu := customer.Handler{Svc: NewCustomerService(d), Production: d.Cfg.IsProduction()}
	cu.Routes(v1, mw.RateLimit(d.Redis, "shop_auth", 30, time.Minute))
	oh := order.Handler{Svc: NewOrderService(d), WebhookSecret: d.Cfg.SepayWebhookSecret, Reconciler: NewReconciler(d)}
	oh.ShopRoutes(v1, cu.RequireCustomer())
	oh.AdminRoutes(ceo, ah.RequireFresh())
	oh.WebhookRoutes(v1)
	ag := agent.Handler{Svc: NewAgentService(d)}
	ag.AgentRoutes(v1, mw.RateLimit(d.Redis, "agent_register", 10, time.Minute))
	ag.AdminRoutes(ceo, ah.RequireFresh())
	if d.Cfg.SwaggerEnabled {
		r.GET("/api/openapi.yaml", func(c *gin.Context) { c.Data(http.StatusOK, "application/yaml; charset=utf-8", api.OpenAPI) })
		r.GET("/api/docs", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", api.SwaggerHTML) })
	}
	r.NoRoute(mw.NotFound)
	return r
}
