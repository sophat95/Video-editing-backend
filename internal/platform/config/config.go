// Package config loads settings from environment variables (architecture §14).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AppEnv          string
	Port            string
	AppURL          string
	LogLevel        string
	DatabaseURL     string
	RedisURL        string
	JWTSecret       []byte
	JWTExpiresIn    time.Duration
	RefreshExpires  time.Duration
	TOTPEncKey      []byte
	CORSOrigins     []string
	SwaggerEnabled  bool
	S3Endpoint      string
	S3PublicURL     string
	S3Region        string
	S3AccessKey     string
	S3SecretKey     string
	S3Bucket        string
	S3BucketProduct string
	S3ForcePath     bool
	S3PresignTTL    time.Duration

	// Skill 01 (QT-02). Sources: fixture (dev/test data), reddit, freelancer.
	LeadScanCron      string
	LeadSources       []string
	LeadFixtureFail   []string
	RedditClientID    string
	RedditSecret      string
	RedditSubreddits  []string
	FreelancerToken   string
	FreelancerQueries []string

	// Shop (QT-08). SMTP_HOST empty = dev mailbox (mail written to the worker log); required in production.
	ShopURL      string
	ShopTokenTTL time.Duration
	SMTPHost     string
	SMTPPort     string
	SMTPUser     string
	SMTPPass     string
	MailFrom     string

	// Orders and SePay (QT-08). Bank fields build the VietQR; the webhook secret verifies X-Sepay-Signature.
	OrderTTL             time.Duration
	DownloadTTL          time.Duration
	SepayAPIKey          string
	SepayAPIURL          string
	SepayWebhookSecret   string
	SepayBankCode        string
	SepayAccountNo       string
	SepayAccountName     string
	PaymentReconcileCron string

	// Skill 03 / AI. The OpenAI key stays on this server (architecture §17); empty = simulated AI (development).
	OpenAIKey        string
	OpenAITranscribe string
	OpenAIVision     string
	OpenAILanguage   string
	VisionMaxFrames  int
	AgentSource      string // agent | auto: Skills 03-06 wait for the editing PC, or simulate when none is paired (dev)
	FigmaToken       string // Skill 04 frame export (UI Motion only); stays on the server like the OpenAI key
}

func list(key, def string) []string {
	out := []string{}
	for _, v := range strings.Split(env(key, def), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (c Config) IsProduction() bool { return c.AppEnv == "production" }

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func duration(key, def string) (time.Duration, error) {
	d, err := time.ParseDuration(env(key, def))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

// Load reads and validates config. Secrets have no defaults.
func Load() (Config, error) {
	c := Config{
		AppEnv:          env("APP_ENV", "development"),
		Port:            env("PORT", "8080"),
		AppURL:          env("APP_URL", "http://localhost:8080"),
		LogLevel:        env("LOG_LEVEL", "info"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		RedisURL:        os.Getenv("REDIS_URL"),
		JWTSecret:       []byte(os.Getenv("JWT_SECRET")),
		SwaggerEnabled:  env("SWAGGER_ENABLED", "true") == "true",
		S3Endpoint:      os.Getenv("S3_ENDPOINT"),
		S3PublicURL:     env("S3_PUBLIC_ENDPOINT", os.Getenv("S3_ENDPOINT")),
		S3Region:        env("S3_REGION", "us-east-1"),
		S3AccessKey:     os.Getenv("S3_ACCESS_KEY_ID"),
		S3SecretKey:     os.Getenv("S3_SECRET_ACCESS_KEY"),
		S3Bucket:        env("S3_BUCKET_ARTIFACTS", "artifacts"),
		S3BucketProduct: env("S3_BUCKET_PRODUCTS", "products"),
		S3ForcePath:     env("S3_FORCE_PATH_STYLE", "true") == "true",
		LeadScanCron:    os.Getenv("LEAD_SCAN_CRON"),
		LeadFixtureFail: list("LEAD_FIXTURE_FAIL", ""),
		RedditClientID:  os.Getenv("REDDIT_CLIENT_ID"),
		RedditSecret:    os.Getenv("REDDIT_CLIENT_SECRET"),
		FreelancerToken: os.Getenv("FREELANCER_OAUTH_TOKEN"),
		// Q-03 (Freelancer keywords per niche) is open: one query per niche until the CEO lists them.
		RedditSubreddits:     list("REDDIT_SUBREDDITS", "forhire,VideoEditing,motiongraphics"),
		FreelancerQueries:    list("FREELANCER_QUERIES", "motion graphics,blender 3d animation,real estate video,talking head video editing"),
		ShopURL:              env("SHOP_URL", "http://localhost:3000"),
		SMTPHost:             os.Getenv("SMTP_HOST"),
		SMTPPort:             env("SMTP_PORT", "587"),
		SMTPUser:             os.Getenv("SMTP_USER"),
		SMTPPass:             os.Getenv("SMTP_PASS"),
		MailFrom:             env("MAIL_FROM", "Creative Agency OS <no-reply@localhost>"),
		SepayAPIKey:          os.Getenv("SEPAY_API_KEY"),
		SepayAPIURL:          env("SEPAY_API_URL", "https://my.sepay.vn"),
		SepayWebhookSecret:   os.Getenv("SEPAY_WEBHOOK_SECRET"),
		SepayBankCode:        os.Getenv("SEPAY_BANK_CODE"),
		SepayAccountNo:       os.Getenv("SEPAY_ACCOUNT_NO"),
		SepayAccountName:     os.Getenv("SEPAY_ACCOUNT_NAME"),
		PaymentReconcileCron: env("PAYMENT_RECONCILE_CRON", "*/10 * * * *"),
		OpenAIKey:            os.Getenv("OPENAI_API_KEY"),
		OpenAITranscribe:     env("OPENAI_TRANSCRIBE_MODEL", "whisper-1"),
		OpenAIVision:         env("OPENAI_VISION_MODEL", "gpt-4o"),
		OpenAILanguage:       os.Getenv("OPENAI_LANGUAGE"),
	}
	c.AgentSource = env("AGENT_SOURCE", env("SKILL03_SOURCE", map[bool]string{true: "agent", false: "auto"}[c.IsProduction()]))
	c.FigmaToken = os.Getenv("FIGMA_TOKEN")
	defSources := "fixture"
	if c.IsProduction() {
		defSources = "freelancer,reddit"
	}
	c.LeadSources = list("LEAD_SOURCES", defSources)
	for _, o := range strings.Split(env("CORS_ORIGINS", ""), ",") {
		if o = strings.TrimSpace(o); o != "" {
			c.CORSOrigins = append(c.CORSOrigins, o)
		}
	}
	var err error
	if c.JWTExpiresIn, err = duration("JWT_EXPIRES_IN", "15m"); err != nil {
		return c, err
	}
	if c.RefreshExpires, err = duration("REFRESH_EXPIRES_IN", "168h"); err != nil {
		return c, err
	}
	if c.S3PresignTTL, err = duration("S3_PRESIGN_TTL", "15m"); err != nil {
		return c, err
	}
	if c.ShopTokenTTL, err = duration("SHOP_SESSION_TTL", "720h"); err != nil {
		return c, err
	}
	h, err := strconv.Atoi(env("ORDER_TTL_HOURS", "24"))
	if err != nil || h < 1 || h > 720 {
		return c, errors.New("ORDER_TTL_HOURS must be 1-720")
	}
	c.OrderTTL = time.Duration(h) * time.Hour
	if c.VisionMaxFrames, err = strconv.Atoi(env("VISION_MAX_FRAMES", "9")); err != nil || c.VisionMaxFrames < 1 || c.VisionMaxFrames > 30 {
		return c, errors.New("VISION_MAX_FRAMES must be 1-30 (QT-04 Q-03)")
	}
	if c.AgentSource != "agent" && c.AgentSource != "auto" {
		return c, errors.New("AGENT_SOURCE must be agent or auto")
	}
	if c.DownloadTTL, err = duration("DOWNLOAD_LINK_TTL", "24h"); err != nil {
		return c, err
	}
	if c.DownloadTTL < time.Minute || c.DownloadTTL > 7*24*time.Hour {
		return c, errors.New("DOWNLOAD_LINK_TTL must be between 1m and 168h (S3 presign limit)")
	}
	var errs []error
	for _, src := range c.LeadSources {
		if src != "fixture" && src != "reddit" && src != "freelancer" {
			errs = append(errs, fmt.Errorf("LEAD_SOURCES: unknown source %q", src))
		}
		if src == "fixture" && c.IsProduction() {
			errs = append(errs, errors.New("LEAD_SOURCES: fixture is not allowed in production"))
		}
	}
	if c.IsProduction() && (c.SepayWebhookSecret == "" || c.SepayBankCode == "" || c.SepayAccountNo == "" || c.SepayAccountName == "") {
		errs = append(errs, errors.New("SEPAY_WEBHOOK_SECRET, SEPAY_BANK_CODE, SEPAY_ACCOUNT_NO, SEPAY_ACCOUNT_NAME are required in production"))
	}
	if u, perr := url.Parse(c.ShopURL); perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" {
		errs = append(errs, errors.New("SHOP_URL must be an http(s) origin, e.g. https://shop.example.com"))
	}
	if c.IsProduction() && c.SMTPHost == "" {
		errs = append(errs, errors.New("SMTP_HOST is required in production (dev mailbox only in development)"))
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if c.RedisURL == "" {
		errs = append(errs, errors.New("REDIS_URL is required"))
	}
	if len(c.JWTSecret) < 32 {
		errs = append(errs, errors.New("JWT_SECRET must be at least 32 bytes"))
	}
	if k := os.Getenv("TOTP_ENC_KEY"); k != "" {
		if c.TOTPEncKey, err = base64.StdEncoding.DecodeString(k); err != nil || len(c.TOTPEncKey) != 32 {
			errs = append(errs, errors.New("TOTP_ENC_KEY must be base64 of 32 bytes"))
		}
	} else {
		errs = append(errs, errors.New("TOTP_ENC_KEY is required"))
	}
	return c, errors.Join(errs...)
}
