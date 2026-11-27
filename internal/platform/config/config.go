// Package config loads settings from environment variables (architecture §14).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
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
	}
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
	var errs []error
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
