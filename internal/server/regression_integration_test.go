//go:build integration

package server

import (
	"context"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

// Regressions from the Dev integration check of 2026-11-28 (docs/02-ky-thuat/2026-11-28-bao-cao-kiem-tra-tich-hop-dev.md).

// INT-01: budget_usd kept its integer part only (NULLIF($5,0) typed the parameter as integer).
func TestINT01_BudgetKeepsDecimals(t *testing.T) {
	w := newCEO(t)
	r := w.do(w.c, "POST", "/api/v1/projects", w.token, map[string]any{"client": uniq("Budget"), "niche": "UI Motion", "job": "decimal budget", "budget_usd": 750.5})
	if r.Status != 201 {
		t.Fatalf("create: %d %v", r.Status, r.Body)
	}
	id := r.Body["id"].(string)
	var db float64
	if err := w.d.DB.QueryRow(context.Background(), `SELECT budget_usd::float8 FROM projects WHERE id = $1`, id).Scan(&db); err != nil {
		t.Fatal(err)
	}
	got := w.do(w.c, "GET", "/api/v1/projects/"+id, w.token, nil).Body["project"].(map[string]any)["budget_usd"]
	if db != 750.5 || got != 750.5 {
		t.Fatalf("budget: db=%v api=%v, want 750.5", db, got)
	}
}

// INT-02: jobs.started_at was always equal to finished_at (both NOW() = transaction start).
func TestINT02_JobStartedBeforeFinished(t *testing.T) {
	w := newCEO(t)
	id := w.create(uniq("Timing"), "job timestamps")
	w.drain()
	if n := w.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND status = 'done' AND started_at IS NOT NULL AND finished_at > started_at`, id); n != 1 {
		t.Fatalf("done job with started_at < finished_at: %d, want 1", n)
	}
}

// INT-03: logout revoked only the current access token; one issued earlier in the same family stayed valid.
func TestINT03_LogoutRevokesWholeFamily(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, _ := e.enroll(c)
	first := e.login(c, secret, time.Now().Add(30*time.Second))
	rn := e.do(c, "POST", "/api/v1/auth/renew", "", nil)
	if rn.Status != 200 {
		t.Fatalf("renew: %d %v", rn.Status, rn.Body)
	}
	second := rn.Body["access_token"].(string)
	if r := e.do(c, "GET", "/api/v1/auth/me", first, nil); r.Status != 200 {
		t.Fatalf("earlier token before logout: %d", r.Status)
	}
	if r := e.do(c, "POST", "/api/v1/auth/logout", second, nil); r.Status/100 != 2 {
		t.Fatalf("logout: %d %v", r.Status, r.Body)
	}
	for name, tok := range map[string]string{"earlier": first, "current": second} {
		if r := e.do(c, "GET", "/api/v1/auth/me", tok, nil); r.Status != 401 {
			t.Fatalf("%s access token after logout: %d, want 401", name, r.Status)
		}
	}
}

// INT-04: last_login_at was written after the password step, before the second factor.
func TestINT04_LastLoginOnlyAfterSecondFactor(t *testing.T) {
	e := setup(t)
	c := e.client()
	secret, _ := e.enroll(c)
	ctx := context.Background()
	var before *time.Time
	_ = e.d.DB.QueryRow(ctx, `SELECT last_login_at FROM users WHERE email = $1`, ownerEmail).Scan(&before)
	r := e.do(c, "POST", "/api/v1/auth/login", "", map[string]string{"email": ownerEmail, "password": ownerPass})
	if r.Status != 200 || r.Body["mfa_required"] != true {
		t.Fatalf("login: %d %v", r.Status, r.Body)
	}
	var mid *time.Time
	_ = e.d.DB.QueryRow(ctx, `SELECT last_login_at FROM users WHERE email = $1`, ownerEmail).Scan(&mid)
	if (before == nil) != (mid == nil) || (before != nil && !before.Equal(*mid)) {
		t.Fatalf("last_login_at changed before TOTP: %v -> %v", before, mid)
	}
	code, _ := totp.GenerateCode(secret, time.Now().Add(30*time.Second))
	if v := e.do(c, "POST", "/api/v1/auth/mfa/verify", "", map[string]string{"mfa_token": r.Body["mfa_token"].(string), "code": code}); v.Status != 200 {
		t.Fatalf("mfa verify: %d %v", v.Status, v.Body)
	}
	var after *time.Time
	_ = e.d.DB.QueryRow(ctx, `SELECT last_login_at FROM users WHERE email = $1`, ownerEmail).Scan(&after)
	if after == nil || (mid != nil && !after.After(*mid)) {
		t.Fatalf("last_login_at not set after TOTP: %v -> %v", mid, after)
	}
}
