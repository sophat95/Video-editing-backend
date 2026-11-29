// Package customer is the buyer account of the shop (QT-08 step 21, architecture §7): sign up and sign in with a
// 6-digit code sent by email, no password. The session is a JWT with aud=cao-shop in an HttpOnly cookie; CEO
// routes refuse it (D7-02) and buyers never reach project data (D7-07).
package customer

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	cao "github.com/sophat95/Video-editing-backend/internal/mail"
	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

const (
	OTPTTL      = 10 * time.Minute
	MaxAttempts = 5
)

var (
	ErrEmail       = httpx.New(http.StatusBadRequest, "INVALID_EMAIL", "Email không hợp lệ.")
	ErrName        = httpx.New(http.StatusBadRequest, "INVALID_NAME", "Tên tối đa 80 ký tự.")
	ErrCode        = httpx.New(http.StatusBadRequest, "INVALID_OTP", "Mã không đúng.")
	ErrNoCode      = httpx.New(http.StatusBadRequest, "OTP_NOT_FOUND", "Chưa có mã còn hiệu lực cho email này. Bấm gửi mã.")
	ErrExpiredCode = httpx.New(http.StatusBadRequest, "OTP_EXPIRED", "Mã đã hết hạn. Bấm gửi mã mới.")
	ErrUnauth      = httpx.New(http.StatusUnauthorized, "UNAUTHENTICATED", "Bạn chưa đăng nhập.")
)

func tooMany() *httpx.Error {
	e := httpx.RateLimited(int((15 * time.Minute).Seconds()))
	e.Message = "Nhập sai quá nhiều lần hoặc gửi mã quá nhiều. Thử lại sau 15 phút."
	return e
}

type Customer struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	Name            string     `json:"name"`
	EmailVerifiedAt time.Time  `json:"email_verified_at"`
	LastLoginAt     *time.Time `json:"last_login_at"`
	CreatedAt       time.Time  `json:"created_at"`
}

type Service struct {
	DB     *pgxpool.Pool
	Redis  *redis.Client
	Signer auth.Signer
	TTL    time.Duration
	Pepper []byte // JWT secret: OTPs are stored as HMAC(pepper, email:code)
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NormalizeEmail accepts a bare address only ("a@b.vn", not "Name <a@b.vn>") and lowercases it.
func NormalizeEmail(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e || a.Name != "" || len(e) > 254 || !strings.Contains(e[strings.IndexByte(e, '@'):], ".") {
		return "", ErrEmail
	}
	return e, nil
}

func (s *Service) hash(email, code string) string {
	m := hmac.New(sha256.New, s.Pepper)
	m.Write([]byte(email + ":" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func sixDigits() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// limit counts one hit on key and refuses past max within window.
func (s *Service) limit(ctx context.Context, key string, max int64, window time.Duration) error {
	k := cache.Prefix + "rate_limit:" + key
	n, err := s.Redis.Incr(ctx, k).Result()
	if err != nil {
		return err
	}
	if n == 1 {
		s.Redis.Expire(ctx, k, window)
	}
	if n > max {
		return tooMany()
	}
	return nil
}

// RequestOTP replaces any earlier code for the email and queues the mail. It answers the same way whether the
// email is a customer or not (no account enumeration).
func (s *Service) RequestOTP(ctx context.Context, rawEmail, ip string) error {
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	if err := s.limit(ctx, "shop_otp:ip:"+ip, 20, 15*time.Minute); err != nil {
		return err
	}
	if err := s.limit(ctx, "shop_otp:email:"+email, 5, 15*time.Minute); err != nil {
		return err
	}
	code, err := sixDigits()
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE customer_otps SET used_at = NOW() WHERE email = $1 AND used_at IS NULL`, email); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO customer_otps (email, code_hash, expires_at, ip) VALUES ($1, $2, $3, $4)`,
		email, s.hash(email, code), s.now().Add(OTPTTL), ip); err != nil {
		return err
	}
	if err := cao.Enqueue(ctx, tx, email, "otp", map[string]string{"code": code, "minutes": fmt.Sprint(int(OTPTTL.Minutes()))}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// VerifyOTP checks the newest live code. The 5th wrong code burns it and answers 429 (D7-01).
func (s *Service) VerifyOTP(ctx context.Context, rawEmail, code, name string) (*Customer, string, time.Time, error) {
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 80 || strings.ContainsRune(name, 0) {
		return nil, "", time.Time{}, ErrName
	}
	code = strings.TrimSpace(code)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var hash string
	var attempts int
	var exp time.Time
	err = tx.QueryRow(ctx, `SELECT id, code_hash, attempts, expires_at FROM customer_otps WHERE email = $1 AND used_at IS NULL
		ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, email).Scan(&id, &hash, &attempts, &exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", time.Time{}, ErrNoCode
	}
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if attempts >= MaxAttempts {
		return nil, "", time.Time{}, tooMany()
	}
	if !s.now().Before(exp) {
		return nil, "", time.Time{}, ErrExpiredCode
	}
	if !hmac.Equal([]byte(hash), []byte(s.hash(email, code))) {
		attempts++
		used := "NULL"
		if attempts >= MaxAttempts {
			used = "NOW()"
		}
		if _, err := tx.Exec(ctx, `UPDATE customer_otps SET attempts = $2, used_at = `+used+` WHERE id = $1`, id, attempts); err != nil {
			return nil, "", time.Time{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, "", time.Time{}, err
		}
		if attempts >= MaxAttempts {
			return nil, "", time.Time{}, tooMany()
		}
		e := *ErrCode
		e.Message = fmt.Sprintf("Mã không đúng. Còn %d lần thử.", MaxAttempts-attempts)
		return nil, "", time.Time{}, &e
	}
	if _, err := tx.Exec(ctx, `UPDATE customer_otps SET used_at = NOW() WHERE id = $1`, id); err != nil {
		return nil, "", time.Time{}, err
	}
	c := &Customer{}
	err = tx.QueryRow(ctx, `INSERT INTO customers (email, name, email_verified_at, last_login_at) VALUES ($1, $2, NOW(), NOW())
		ON CONFLICT (email) DO UPDATE SET last_login_at = NOW(), name = CASE WHEN EXCLUDED.name <> '' THEN EXCLUDED.name ELSE customers.name END
		RETURNING id, email, name, email_verified_at, last_login_at, created_at`, email, name).
		Scan(&c.ID, &c.Email, &c.Name, &c.EmailVerifiedAt, &c.LastLoginAt, &c.CreatedAt)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", time.Time{}, err
	}
	tok, cl, err := s.Signer.IssueShop(c.ID, s.TTL, s.now())
	if err != nil {
		return nil, "", time.Time{}, err
	}
	return c, tok, cl.ExpiresAt.Time, nil
}

func revokedKey(jti string) string { return cache.Prefix + "shop_revoked_jti:" + jti }

// Authenticate turns a shop token into its customer.
func (s *Service) Authenticate(ctx context.Context, raw string) (*Customer, *auth.ShopClaims, error) {
	cl, err := s.Signer.ParseShop(raw)
	if err != nil {
		return nil, nil, ErrUnauth
	}
	if n, _ := s.Redis.Exists(ctx, revokedKey(cl.ID)).Result(); n > 0 {
		return nil, nil, ErrUnauth
	}
	id, err := uuid.Parse(cl.Subject)
	if err != nil {
		return nil, nil, ErrUnauth
	}
	c := &Customer{}
	err = s.DB.QueryRow(ctx, `SELECT id, email, name, email_verified_at, last_login_at, created_at FROM customers WHERE id = $1`, id).
		Scan(&c.ID, &c.Email, &c.Name, &c.EmailVerifiedAt, &c.LastLoginAt, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrUnauth
	}
	if err != nil {
		return nil, nil, err
	}
	return c, cl, nil
}

func (s *Service) Logout(ctx context.Context, cl *auth.ShopClaims) error {
	return s.Redis.Set(ctx, revokedKey(cl.ID), 1, time.Until(cl.ExpiresAt.Time)+time.Minute).Err()
}
