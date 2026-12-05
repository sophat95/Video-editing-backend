//go:build integration

// Integration tests run the real router against PostgreSQL and Redis.
// Run: TEST_DATABASE_URL=... TEST_REDIS_URL=redis://localhost:6379/15 go test -tags integration ./internal/server/
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/config"
	"github.com/sophat95/Video-editing-backend/internal/platform/db"
	"github.com/sophat95/Video-editing-backend/internal/storage"
)

const (
	ownerEmail = "ceo.test@creativeagencyos.vn"
	ownerPass  = "integration-pass-2026"
)

type env struct {
	t   *testing.T
	srv *httptest.Server
	d   Deps
}

func setup(t *testing.T) *env { return setupWith(t, nil) }

// setupWith lets a test adjust the dependencies (e.g. lead sources) before the router is built.
func setupWith(t *testing.T, adjust func(*Deps)) *env {
	t.Helper()
	dbURL, redisURL := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_REDIS_URL")
	if dbURL == "" || redisURL == "" {
		t.Skip("TEST_DATABASE_URL / TEST_REDIS_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE users, refresh_tokens, recovery_codes, auth_audit CASCADE`); err != nil {
		t.Fatal(err)
	}
	rdb, err := cache.Open(ctx, redisURL)
	if err != nil {
		t.Fatal(err)
	}
	rdb.FlushDB(ctx)
	cfg := config.Config{AppEnv: "development", AppURL: "http://test", JWTSecret: []byte(strings.Repeat("k", 32)),
		JWTExpiresIn: 15 * time.Minute, RefreshExpires: 24 * time.Hour, TOTPEncKey: bytes.Repeat([]byte{7}, 32)}
	d := Deps{Cfg: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: pool, Redis: rdb, Store: &memStore{objs: map[string][]byte{}},
		Products: &memStore{objs: map[string][]byte{}}}
	if adjust != nil {
		adjust(&d)
	}
	srv := httptest.NewServer(Router(d))
	t.Cleanup(func() { srv.Close(); rdb.Close(); pool.Close() })
	if _, err := NewAuthService(d).CreateOwner(ctx, ownerEmail, ownerPass); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, srv: srv, d: d}
}

// memStore stands in for MinIO: Gate 2 saves proposal_final.md through it.
type memStore struct {
	mu   sync.Mutex
	objs map[string][]byte
	fail bool
}

func (m *memStore) Put(_ context.Context, key string, body []byte, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("minio down (test)")
	}
	m.objs[key] = append([]byte(nil), body...)
	return nil
}

func (m *memStore) PresignGet(_ context.Context, key string) (string, error) {
	return "http://minio.test/" + key + "?X-Amz-Signature=test", nil
}

func (m *memStore) PresignPut(_ context.Context, key string, size int64, _ string) (string, error) {
	return fmt.Sprintf("http://minio.test/products/%s?size=%d&X-Amz-Signature=test", key, size), nil
}

func (m *memStore) PresignDownload(_ context.Context, key, fileName string, ttl time.Duration) (string, error) {
	return fmt.Sprintf("http://minio.test/products/%s?file=%s&X-Amz-Expires=%d", key, fileName, int(ttl.Seconds())), nil
}

func (m *memStore) Open(_ context.Context, key string) (io.ReadCloser, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, 0, storage.ErrNoObject
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

func (m *memStore) put(key string, b []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = b
}

func (m *memStore) get(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	return string(b), ok
}

func (e *env) client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

type resp struct {
	Status int
	Body   map[string]any
	Header http.Header
}

func (e *env) do(c *http.Client, method, path, token string, body any, hdr ...string) resp {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	out := resp{Status: res.StatusCode, Header: res.Header, Body: map[string]any{}}
	_ = json.NewDecoder(res.Body).Decode(&out.Body)
	return out
}

func errCode(r resp) string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		return e["code"].(string)
	}
	return ""
}

// enroll performs first login + TOTP enrollment and returns the secret and recovery codes.
func (e *env) enroll(c *http.Client) (string, []string) {
	e.t.Helper()
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	if r.Status != 200 || r.Body["mfa_setup_required"] != true {
		e.t.Fatalf("first login: %d %v", r.Status, r.Body)
	}
	tok := r.Body["access_token"].(string)
	if s := e.do(c, "GET", "/api/v1/auth/sessions", tok, nil); s.Status != 403 || errCode(s) != "MFA_SETUP_REQUIRED" {
		e.t.Fatalf("non-MFA session must be limited: %d %v", s.Status, s.Body)
	}
	s := e.do(c, "POST", "/api/v1/auth/mfa/setup", tok, nil)
	if s.Status != 200 {
		e.t.Fatalf("setup: %d %v", s.Status, s.Body)
	}
	if _, err := base64.StdEncoding.DecodeString(s.Body["qr_png_base64"].(string)); err != nil {
		e.t.Fatal("qr is not base64")
	}
	secret := s.Body["secret"].(string)
	code, _ := totp.GenerateCode(secret, time.Now())
	en := e.do(c, "POST", "/api/v1/auth/mfa/enable", tok, map[string]string{"code": code})
	if en.Status != 200 || en.Body["mfa"] != true {
		e.t.Fatalf("enable: %d %v", en.Status, en.Body)
	}
	var codes []string
	for _, v := range en.Body["recovery_codes"].([]any) {
		codes = append(codes, v.(string))
	}
	if len(codes) != 8 {
		e.t.Fatalf("expected 8 recovery codes, got %d", len(codes))
	}
	if s := e.do(c, "GET", "/api/v1/auth/sessions", en.Body["access_token"].(string), nil); s.Status != 200 {
		e.t.Fatalf("MFA session sessions: %d", s.Status)
	}
	if r := e.do(c, "GET", "/api/v1/auth/me", tok, nil); r.Status != 401 {
		e.t.Fatalf("pre-MFA access token must be revoked after enable: %d", r.Status)
	}
	return secret, codes
}

// login does password + TOTP and returns the access token.
func (e *env) login(c *http.Client, secret string, at time.Time) string {
	e.t.Helper()
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	if r.Status != 200 || r.Body["mfa_required"] != true || r.Header.Get("Set-Cookie") != "" {
		e.t.Fatalf("login must stop at MFA without tokens: %d %v %q", r.Status, r.Body, r.Header.Get("Set-Cookie"))
	}
	code, _ := totp.GenerateCode(secret, at)
	v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": code})
	if v.Status != 200 {
		e.t.Fatalf("mfa verify: %d %v", v.Status, v.Body)
	}
	return v.Body["access_token"].(string)
}

func TestD2_01_NoPublicRegister(t *testing.T) {
	e := setup(t)
	c := e.client()
	if r := e.do(c, "POST", "/api/v1/auth/register", "", map[string]string{"email": "x@y.z", "password": "123456789012"}); r.Status != 404 {
		t.Fatalf("register: %d", r.Status)
	}
	if r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": "nobody@x.vn", "password": ownerPass}); r.Status != 401 || errCode(r) != "INVALID_CREDENTIALS" {
		t.Fatalf("unknown email: %d %v", r.Status, r.Body)
	}
	if r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": "wrong-pass-123"}); r.Status != 401 || errCode(r) != "INVALID_CREDENTIALS" {
		t.Fatalf("wrong password must look identical: %d %v", r.Status, r.Body)
	}
}

func TestD2_02_MFARequiredAnd429(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, _ := e.enroll(c)
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	if r.Body["mfa_required"] != true || r.Body["access_token"] != nil {
		t.Fatalf("expected mfa_required without token: %v", r.Body)
	}
	mt := r.Body["mfa_token"].(string)
	for i := 1; i <= 5; i++ {
		v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": mt, "code": "000000"})
		want := 401
		if i == 5 {
			want = 429
		}
		if v.Status != want {
			t.Fatalf("attempt %d: got %d %v", i, v.Status, v.Body)
		}
	}
	// After 5 failures even a correct code is refused for the window.
	r = e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	code, _ := totp.GenerateCode(secret, time.Now())
	if v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": code}); v.Status != 429 {
		t.Fatalf("locked window must return 429, got %d", v.Status)
	}
}

func TestD2_03_RefreshReuseRevokesAllSessions(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, _ := e.enroll(c)
	native := e.client()
	r := e.do(native, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	code, _ := totp.GenerateCode(secret, time.Now().Add(30*time.Second)) // next step: avoids replay guard
	v := e.do(native, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": code}, "X-Client-Type", "native")
	if v.Status != 200 || v.Body["refresh_token"] == nil {
		t.Fatalf("native verify: %d %v", v.Status, v.Body)
	}
	old := v.Body["refresh_token"].(string)
	n := e.do(native, "POST", "/api/v1/auth/renew", "", map[string]string{"refresh_token": old}, "X-Client-Type", "native")
	if n.Status != 200 || n.Body["refresh_token"] == old {
		t.Fatalf("renew must rotate: %d %v", n.Status, n.Body)
	}
	newAccess, newRefresh := n.Body["access_token"].(string), n.Body["refresh_token"].(string)
	if r := e.do(native, "GET", "/api/v1/auth/me", newAccess, nil); r.Status != 200 {
		t.Fatalf("new access: %d", r.Status)
	}
	reuse := e.do(native, "POST", "/api/v1/auth/renew", "", map[string]string{"refresh_token": old}, "X-Client-Type", "native")
	if reuse.Status != 401 || errCode(reuse) != "REUSE_DETECTED" {
		t.Fatalf("reuse: %d %v", reuse.Status, reuse.Body)
	}
	if r := e.do(native, "GET", "/api/v1/auth/me", newAccess, nil); r.Status != 401 {
		t.Fatalf("access token must die after reuse (token_version): %d", r.Status)
	}
	if r := e.do(native, "POST", "/api/v1/auth/renew", "", map[string]string{"refresh_token": newRefresh}, "X-Client-Type", "native"); r.Status != 401 {
		t.Fatalf("other refresh tokens must be revoked: %d", r.Status)
	}
	if r := e.do(c, "POST", "/api/v1/auth/renew", "", nil); r.Status != 401 {
		t.Fatalf("browser session must also be revoked: %d", r.Status)
	}
}

func TestCookieRenewAndLogout(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, _ := e.enroll(c)
	access := e.login(c, secret, time.Now().Add(30*time.Second))
	r := e.do(c, "POST", "/api/v1/auth/renew", "", nil)
	if r.Status != 200 {
		t.Fatalf("cookie renew: %d %v", r.Status, r.Body)
	}
	ck := r.Header.Get("Set-Cookie")
	if !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "Path=/api/v1/auth") || !strings.Contains(ck, "SameSite=Lax") {
		t.Fatalf("cookie attributes: %q", ck)
	}
	if r.Body["refresh_token"] != nil {
		t.Fatal("browser must not receive refresh token in body")
	}
	newAccess := r.Body["access_token"].(string)
	if r := e.do(c, "POST", "/api/v1/auth/logout", newAccess, nil); r.Status != 204 {
		t.Fatalf("logout: %d", r.Status)
	}
	if r := e.do(c, "GET", "/api/v1/auth/me", newAccess, nil); r.Status != 401 {
		t.Fatalf("blacklisted jti accepted: %d", r.Status)
	}
	if r := e.do(c, "POST", "/api/v1/auth/renew", "", nil); r.Status != 401 {
		t.Fatalf("refresh after logout: %d", r.Status)
	}
	_ = access
}

func TestPasswordLockout(t *testing.T) {
	e := setup(t)
	c := e.client()
	for i := 0; i < 5; i++ {
		e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": "wrong-pass-123"})
	}
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	if r.Status != 423 || errCode(r) != "LOCKED_OUT" {
		t.Fatalf("expected lockout: %d %v", r.Status, r.Body)
	}
}

func TestRecoveryCodeSingleUseAndTOTPReplay(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, codes := e.enroll(c)
	for i, want := range []int{200, 401} {
		r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
		v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": strings.ToLower(codes[0])})
		if v.Status != want {
			t.Fatalf("recovery use %d: %d", i, v.Status)
		}
	}
	at := time.Now().Add(-30 * time.Second)
	e.login(c, secret, at)
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	code, _ := totp.GenerateCode(secret, at)
	if v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": code}); v.Status != 401 {
		t.Fatalf("replayed TOTP accepted: %d", v.Status)
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	e := setup(t)
	e.do(e.client(), "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": "wrong-pass-123"})
	ctx := context.Background()
	var n int
	_ = e.d.DB.QueryRow(ctx, `SELECT count(*) FROM auth_audit WHERE event = 'login.failed'`).Scan(&n)
	if n != 1 {
		t.Fatalf("expected 1 login.failed audit row, got %d", n)
	}
	if _, err := e.d.DB.Exec(ctx, `DELETE FROM auth_audit`); err == nil {
		t.Fatal("audit rows must not be deletable")
	}
	var leaked int
	_ = e.d.DB.QueryRow(ctx, `SELECT count(*) FROM auth_audit WHERE detail::text ILIKE '%`+ownerPass+`%'`).Scan(&leaked)
	if leaked != 0 {
		t.Fatal("password leaked into audit")
	}
}
