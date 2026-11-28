// Package auth implements CEO login per .claude/references/auth-flow.md and architecture §7:
// no public registration, Argon2id passwords, mandatory TOTP, 15-minute JWT access tokens,
// opaque single-use refresh tokens with rotation and reuse detection, Redis JTI blacklist.
package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

const (
	TOTPIssuer        = "Creative Agency OS"
	maxFailedLogins   = 5
	lockDuration      = 15 * time.Minute
	loginLimitPerIP   = 30
	loginLimitByEmail = 10
	loginWindow       = 15 * time.Minute
	maxMFAFailures    = 5
	mfaWindow         = 15 * time.Minute
	mfaTokenTTL       = 5 * time.Minute
	FreshAge          = 15 * time.Minute
	recoveryCodeCount = 8
)

type Meta struct{ IP, UserAgent string }

type TokenPair struct {
	AccessToken    string
	AccessExpires  time.Time
	RefreshToken   string
	RefreshExpires time.Time
	MFA            bool
}

type LoginResult struct {
	MFARequired bool
	MFAToken    string
	Tokens      *TokenPair
}

type Service struct {
	Repo       Repo
	Redis      *redis.Client
	Signer     Signer
	EncKey     []byte
	RefreshTTL time.Duration
	Log        *slog.Logger
	Now        func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func key(parts ...string) string { return cache.Prefix + strings.Join(parts, ":") }

// counter increments a fixed-window counter and returns the new value and remaining TTL.
func (s *Service) counter(ctx context.Context, k string, window time.Duration) (int64, time.Duration, error) {
	n, err := s.Redis.Incr(ctx, k).Result()
	if err != nil {
		return 0, 0, err
	}
	if n == 1 {
		s.Redis.Expire(ctx, k, window)
	}
	ttl, _ := s.Redis.TTL(ctx, k).Result()
	return n, ttl, nil
}

func (s *Service) audit(ctx context.Context, event string, userID *uuid.UUID, m Meta, detail map[string]any) {
	// Fire-and-forget: audit failure never blocks auth (auth-flow §11.4).
	if err := s.Repo.Audit(context.WithoutCancel(ctx), event, userID, m.IP, m.UserAgent, detail); err != nil {
		s.Log.Error("auth audit", "event", event, "error", err)
	}
}

func (s *Service) Login(ctx context.Context, email, password string, m Meta) (*LoginResult, error) {
	email = strings.TrimSpace(email)
	if email == "" || password == "" || len(password) > 256 {
		return nil, httpx.ErrInvalidCredentials
	}
	// Rate limit before touching the DB.
	if n, ttl, err := s.counter(ctx, key("rate_limit", "login", "ip", m.IP), loginWindow); err == nil && n > loginLimitPerIP {
		return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
	}
	if n, ttl, err := s.counter(ctx, key("rate_limit", "login", "email", SHA256Hex(strings.ToLower(email))), loginWindow); err == nil && n > loginLimitByEmail {
		return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
	}
	u, err := s.Repo.UserByEmail(ctx, email)
	if err != nil {
		return nil, err
	}
	if u == nil {
		VerifyPassword(dummyHash, password)
		s.audit(ctx, "login.failed", nil, m, map[string]any{"reason": "unknown_email"})
		return nil, httpx.ErrInvalidCredentials
	}
	if u.LockedUntil != nil && u.LockedUntil.After(s.now()) {
		s.audit(ctx, "login.failed", &u.ID, m, map[string]any{"reason": "locked"})
		return nil, httpx.LockedOut(int(time.Until(*u.LockedUntil).Seconds()) + 1)
	}
	if !VerifyPassword(u.PasswordHash, password) {
		if err := s.Repo.RecordFailedLogin(ctx, u.ID, maxFailedLogins, lockDuration); err != nil {
			return nil, err
		}
		s.audit(ctx, "login.failed", &u.ID, m, map[string]any{"reason": "bad_password"})
		return nil, httpx.ErrInvalidCredentials
	}
	if u.TOTPEnabled {
		// Password was right: clear the bad-password counter, but last_login_at waits for the second factor.
		if err := s.Repo.ResetFailedLogins(ctx, u.ID); err != nil {
			return nil, err
		}
		tok, err := RandomToken(32)
		if err != nil {
			return nil, err
		}
		if err := s.Redis.Set(ctx, key("mfa_challenge", SHA256Hex(tok)), u.ID.String(), mfaTokenTTL).Err(); err != nil {
			return nil, err
		}
		s.audit(ctx, "login.password_ok", &u.ID, m, nil)
		return &LoginResult{MFARequired: true, MFAToken: tok}, nil
	}
	// First login without 2FA: session is limited to enrolling TOTP (MFA=false claim).
	if err := s.Repo.RecordLogin(ctx, u.ID); err != nil {
		return nil, err
	}
	pair, err := s.issue(ctx, u, uuid.New(), s.now(), false, m)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "login.success", &u.ID, m, map[string]any{"mfa": false})
	return &LoginResult{Tokens: pair}, nil
}

func (s *Service) VerifyMFA(ctx context.Context, mfaToken, code string, m Meta) (*TokenPair, error) {
	if mfaToken == "" || code == "" {
		return nil, httpx.ErrBadRequest
	}
	challenge := key("mfa_challenge", SHA256Hex(mfaToken))
	idStr, err := s.Redis.Get(ctx, challenge).Result()
	if errors.Is(err, redis.Nil) {
		return nil, httpx.ErrTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	uid, err := uuid.Parse(idStr)
	if err != nil {
		return nil, httpx.ErrTokenInvalid
	}
	attempts := key("attempts", "mfa", uid.String())
	if n, _ := s.Redis.Get(ctx, attempts).Int64(); n >= maxMFAFailures {
		ttl, _ := s.Redis.TTL(ctx, attempts).Result()
		return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
	}
	u, err := s.Repo.UserByID(ctx, uid)
	if err != nil {
		return nil, err
	}
	if u == nil || !u.TOTPEnabled || u.TOTPSecretEnc == nil {
		return nil, httpx.ErrTokenInvalid
	}
	ok, method, err := s.checkSecondFactor(ctx, u, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		n, ttl, _ := s.counter(ctx, attempts, mfaWindow)
		s.audit(ctx, "mfa.failed", &u.ID, m, map[string]any{"attempt": n})
		if n >= maxMFAFailures {
			s.Redis.Del(ctx, challenge)
			return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
		}
		return nil, httpx.ErrMFACode
	}
	s.Redis.Del(ctx, challenge, attempts)
	if err := s.Repo.RecordLogin(ctx, u.ID); err != nil {
		return nil, err
	}
	pair, err := s.issue(ctx, u, uuid.New(), s.now(), true, m)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "login.success", &u.ID, m, map[string]any{"mfa": true, "method": method})
	return pair, nil
}

// checkSecondFactor accepts a 6-digit TOTP (±1 step, no replay) or an unused recovery code.
func (s *Service) checkSecondFactor(ctx context.Context, u *User, code string) (bool, string, error) {
	code = strings.TrimSpace(code)
	if len(code) == 6 && strings.Trim(code, "0123456789") == "" {
		secret, err := Decrypt(s.EncKey, *u.TOTPSecretEnc)
		if err != nil {
			return false, "", err
		}
		if !validTOTP(code, secret, s.now()) {
			return false, "totp", nil
		}
		fresh, err := s.Redis.SetNX(ctx, key("totp_used", u.ID.String(), code), 1, 2*time.Minute).Result()
		return err == nil && fresh, "totp", err
	}
	ok, err := s.Repo.UseRecoveryCode(ctx, u.ID, SHA256Hex(normalizeRecovery(code)))
	return ok, "recovery_code", err
}

func validTOTP(code, secret string, at time.Time) bool {
	ok, _ := totp.ValidateCustom(code, secret, at, totp.ValidateOpts{Period: 30, Skew: 1, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	return ok
}

func (s *Service) issue(ctx context.Context, u *User, family uuid.UUID, authTime time.Time, mfa bool, m Meta) (*TokenPair, error) {
	now := s.now()
	access, claims, err := s.Signer.Issue(u.ID, u.TokenVersion, authTime, mfa, now)
	if err != nil {
		return nil, err
	}
	raw, err := RandomToken(32)
	if err != nil {
		return nil, err
	}
	exp := now.Add(s.RefreshTTL)
	jti, _ := uuid.Parse(claims.ID)
	if err := s.Repo.InsertRefresh(ctx, u.ID, family, jti, SHA256Hex(raw), mfa, authTime, exp, m.UserAgent, m.IP); err != nil {
		return nil, err
	}
	return &TokenPair{AccessToken: access, AccessExpires: claims.ExpiresAt.Time, RefreshToken: raw, RefreshExpires: exp, MFA: mfa}, nil
}

// Renew rotates the refresh token. Replaying a used token revokes every session (D2-03).
func (s *Service) Renew(ctx context.Context, raw string, m Meta) (*TokenPair, error) {
	if raw == "" {
		return nil, httpx.ErrTokenInvalid
	}
	t, err := s.Repo.RefreshByHash(ctx, SHA256Hex(raw))
	if err != nil {
		return nil, err
	}
	if t == nil || t.ExpiresAt.Before(s.now()) {
		return nil, httpx.ErrTokenInvalid
	}
	if t.Used {
		if err := s.Repo.RevokeAll(ctx, t.UserID); err != nil {
			return nil, err
		}
		s.audit(ctx, "refresh.reuse_detected", &t.UserID, m, map[string]any{"family_id": t.FamilyID.String()})
		return nil, httpx.ErrReuseDetected
	}
	ok, err := s.Repo.ConsumeRefresh(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if !ok { // lost a concurrent renew race; not theft
		return nil, httpx.ErrTokenInvalid
	}
	u, err := s.Repo.UserByID(ctx, t.UserID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, httpx.ErrTokenInvalid
	}
	return s.issue(ctx, u, t.FamilyID, t.AuthTime, t.MFA, m)
}

// Authenticate validates an access token, its JTI blacklist entry and token_version.
func (s *Service) Authenticate(ctx context.Context, raw string) (*Claims, error) {
	c, err := s.Signer.Parse(raw)
	if errors.Is(err, ErrExpired) {
		return nil, httpx.ErrTokenExpired
	}
	if err != nil {
		return nil, httpx.ErrTokenInvalid
	}
	if n, _ := s.Redis.Exists(ctx, key("revoked_jti", c.ID)).Result(); n > 0 {
		return nil, httpx.ErrTokenInvalid
	}
	uid, err := uuid.Parse(c.Subject)
	if err != nil {
		return nil, httpx.ErrTokenInvalid
	}
	u, err := s.Repo.UserByID(ctx, uid)
	if err != nil {
		return nil, err
	}
	if u == nil || u.TokenVersion != c.TokenVersion {
		return nil, httpx.ErrTokenInvalid
	}
	return c, nil
}

// endFamily blacklists every access token still alive in the family, then deletes its refresh tokens.
func (s *Service) endFamily(ctx context.Context, family uuid.UUID) {
	if ids, err := s.Repo.FamilyJTIs(ctx, family, s.now().Add(-s.Signer.TTL-time.Minute)); err == nil && len(ids) > 0 {
		p := s.Redis.Pipeline()
		for _, id := range ids {
			p.Set(ctx, key("revoked_jti", id.String()), 1, s.Signer.TTL+time.Minute)
		}
		if _, err := p.Exec(ctx); err != nil && s.Log != nil {
			s.Log.Warn("revoke family access tokens", "error", err)
		}
	}
	_ = s.Repo.DeleteFamily(ctx, family)
}

func (s *Service) Logout(ctx context.Context, c *Claims, refresh string, m Meta) error {
	if ttl := time.Until(c.ExpiresAt.Time); ttl > 0 {
		if err := s.Redis.Set(ctx, key("revoked_jti", c.ID), 1, ttl+time.Minute).Err(); err != nil {
			return err
		}
	}
	if refresh != "" {
		if t, err := s.Repo.RefreshByHash(ctx, SHA256Hex(refresh)); err == nil && t != nil {
			s.endFamily(ctx, t.FamilyID)
		}
	}
	uid, _ := uuid.Parse(c.Subject)
	s.audit(ctx, "session.revoked", &uid, m, nil)
	return nil
}

func (s *Service) LogoutAll(ctx context.Context, c *Claims, m Meta) error {
	uid, _ := uuid.Parse(c.Subject)
	if err := s.Repo.RevokeAll(ctx, uid); err != nil {
		return err
	}
	s.audit(ctx, "logout_all", &uid, m, nil)
	return nil
}

type MFASetup struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauth_url"`
	QRPNG      string `json:"qr_png_base64"`
}

func (s *Service) fresh(c *Claims) error {
	if s.now().Sub(time.Unix(c.AuthTime, 0)) > FreshAge {
		return httpx.ErrReauthRequired
	}
	return nil
}

// SetupMFA creates (or replaces) a pending TOTP secret; 2FA is enabled only after EnableMFA.
func (s *Service) SetupMFA(ctx context.Context, c *Claims) (*MFASetup, error) {
	if err := s.fresh(c); err != nil {
		return nil, err
	}
	uid, _ := uuid.Parse(c.Subject)
	u, err := s.Repo.UserByID(ctx, uid)
	if err != nil || u == nil {
		return nil, httpx.ErrTokenInvalid
	}
	if u.TOTPEnabled {
		return nil, httpx.New(409, "MFA_ALREADY_ENABLED", "Xác thực 2 bước đã bật.")
	}
	k, err := totp.Generate(totp.GenerateOpts{Issuer: TOTPIssuer, AccountName: u.Email})
	if err != nil {
		return nil, err
	}
	enc, err := Encrypt(s.EncKey, k.Secret())
	if err != nil {
		return nil, err
	}
	if err := s.Repo.SetTOTPSecret(ctx, u.ID, enc); err != nil {
		return nil, err
	}
	img, err := k.Image(220, 220)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return &MFASetup{Secret: k.Secret(), OTPAuthURL: k.URL(), QRPNG: base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
}

// EnableMFA verifies the first code, stores hashed recovery codes and upgrades the session to MFA.
func (s *Service) EnableMFA(ctx context.Context, c *Claims, code, refresh string, m Meta) ([]string, *TokenPair, error) {
	if err := s.fresh(c); err != nil {
		return nil, nil, err
	}
	uid, _ := uuid.Parse(c.Subject)
	u, err := s.Repo.UserByID(ctx, uid)
	if err != nil || u == nil {
		return nil, nil, httpx.ErrTokenInvalid
	}
	if u.TOTPEnabled {
		return nil, nil, httpx.New(409, "MFA_ALREADY_ENABLED", "Xác thực 2 bước đã bật.")
	}
	if u.TOTPSecretEnc == nil {
		return nil, nil, httpx.New(409, "MFA_NOT_SETUP", "Chưa tạo mã QR.")
	}
	secret, err := Decrypt(s.EncKey, *u.TOTPSecretEnc)
	if err != nil {
		return nil, nil, err
	}
	if !validTOTP(strings.TrimSpace(code), secret, s.now()) {
		s.audit(ctx, "mfa.failed", &u.ID, m, map[string]any{"stage": "enable"})
		return nil, nil, httpx.ErrMFACode
	}
	codes := make([]string, recoveryCodeCount)
	hashes := make([]string, recoveryCodeCount)
	for i := range codes {
		if codes[i], err = NewRecoveryCode(); err != nil {
			return nil, nil, err
		}
		hashes[i] = SHA256Hex(codes[i])
	}
	if err := s.Repo.EnableTOTP(ctx, u.ID, hashes); err != nil {
		return nil, nil, err
	}
	s.audit(ctx, "mfa.enabled", &u.ID, m, nil)
	// Replace the pre-MFA session with an MFA session in the same family.
	family := uuid.New()
	if refresh != "" {
		if t, err := s.Repo.RefreshByHash(ctx, SHA256Hex(refresh)); err == nil && t != nil && t.UserID == u.ID {
			family = t.FamilyID
			_ = s.Repo.DeleteFamily(ctx, t.FamilyID) // session upgrade, not an end: other tabs keep their tokens
		}
	}
	_ = s.Redis.Set(ctx, key("revoked_jti", c.ID), 1, time.Until(c.ExpiresAt.Time)+time.Minute).Err()
	pair, err := s.issue(ctx, u, family, time.Unix(c.AuthTime, 0), true, m)
	if err != nil {
		return nil, nil, err
	}
	return codes, pair, nil
}

// Reauth re-checks the second factor on a live MFA session and issues tokens with a fresh auth_time.
// It shares the 5-failures/15-minutes counter with login so it cannot be used to brute-force TOTP.
func (s *Service) Reauth(ctx context.Context, c *Claims, code, refresh string, m Meta) (*TokenPair, error) {
	uid, _ := uuid.Parse(c.Subject)
	attempts := key("attempts", "mfa", uid.String())
	if n, _ := s.Redis.Get(ctx, attempts).Int64(); n >= maxMFAFailures {
		ttl, _ := s.Redis.TTL(ctx, attempts).Result()
		return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
	}
	u, err := s.Repo.UserByID(ctx, uid)
	if err != nil || u == nil || !u.TOTPEnabled || u.TOTPSecretEnc == nil {
		return nil, httpx.ErrTokenInvalid
	}
	ok, method, err := s.checkSecondFactor(ctx, u, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		n, ttl, _ := s.counter(ctx, attempts, mfaWindow)
		s.audit(ctx, "mfa.failed", &u.ID, m, map[string]any{"stage": "reauth", "attempt": n})
		if n >= maxMFAFailures {
			return nil, httpx.RateLimited(int(ttl.Seconds()) + 1)
		}
		return nil, httpx.ErrMFACode
	}
	s.Redis.Del(ctx, attempts)
	family := uuid.New()
	if refresh != "" {
		if t, err := s.Repo.RefreshByHash(ctx, SHA256Hex(refresh)); err == nil && t != nil && t.UserID == u.ID {
			family = t.FamilyID
			_ = s.Repo.DeleteFamily(ctx, t.FamilyID) // session upgrade, not an end: other tabs keep their tokens
		}
	}
	_ = s.Redis.Set(ctx, key("revoked_jti", c.ID), 1, time.Until(c.ExpiresAt.Time)+time.Minute).Err()
	pair, err := s.issue(ctx, u, family, s.now(), true, m)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "session.reauth", &u.ID, m, map[string]any{"method": method})
	return pair, nil
}

func (s *Service) Sessions(ctx context.Context, c *Claims) ([]Session, error) {
	uid, _ := uuid.Parse(c.Subject)
	return s.Repo.ActiveSessions(ctx, uid)
}

// CreateOwner is used only by cmd/admin. There is no public registration endpoint (D2-01).
func (s *Service) CreateOwner(ctx context.Context, email, password string) (uuid.UUID, error) {
	if len(password) < 12 {
		return uuid.Nil, fmt.Errorf("password must be at least 12 characters")
	}
	h, err := HashPassword(password)
	if err != nil {
		return uuid.Nil, err
	}
	return s.Repo.CreateOwner(ctx, strings.TrimSpace(email), h)
}

// ResetPassword is used only by cmd/admin reset-password (blocked in production).
func (s *Service) ResetPassword(ctx context.Context, id uuid.UUID, password string) error {
	if len(password) < 12 {
		return fmt.Errorf("password must be at least 12 characters")
	}
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	return s.Repo.SetPassword(ctx, id, h)
}
