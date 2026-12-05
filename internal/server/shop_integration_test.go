//go:build integration

package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/customer"
	"github.com/sophat95/Video-editing-backend/internal/mail"
)

// Wave 7 acceptance (build-plan D7-01, D7-02, D7-04, D7-06, D7-07) against the real router, PostgreSQL and Redis.

// otp reads the code from the queued mail (the worker has not sent it yet in tests).
func (e *env) otp(email string) string {
	e.t.Helper()
	var code string
	if err := e.d.DB.QueryRow(context.Background(), `SELECT payload->>'code' FROM mail_outbox WHERE to_email = $1 AND template = 'otp' AND status = 'queued'
		ORDER BY id DESC LIMIT 1`, email).Scan(&code); err != nil {
		e.t.Fatalf("no otp mail for %s: %v", email, err)
	}
	return code
}

func (e *env) shopCookie(c *http.Client) string {
	u, _ := url.Parse(e.srv.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == customer.CookieName(false) {
			return ck.Value
		}
	}
	return ""
}

func (e *env) shopLogin(c *http.Client, email string) resp {
	e.t.Helper()
	if r := e.do(c, "POST", "/api/v1/shop/auth/otp/request", "", map[string]any{"email": email}); r.Status != 202 {
		e.t.Fatalf("request otp: %d %v", r.Status, r.Body)
	}
	return e.do(c, "POST", "/api/v1/shop/auth/otp/verify", "", map[string]any{"email": email, "code": e.otp(strings.ToLower(email)), "name": "Linh Trần"})
}

func wrong(code string) string {
	if code == "000000" {
		return "111111"
	}
	return "000000"
}

// D7-01: email → OTP → signed in; 5 wrong codes → 429; an expired code is refused.
func TestD7_01_OTPSignIn(t *testing.T) {
	e := setup(t)
	email := "linh." + strings.ToLower(uniq("x")[2:]) + "@example.vn"
	c := e.client()
	if r := e.do(c, "POST", "/api/v1/shop/auth/otp/request", "", map[string]any{"email": "Linh <" + email + ">"}); r.Status != 400 || errCode(r) != "INVALID_EMAIL" {
		t.Fatalf("display-name email accepted: %d %v", r.Status, r.Body)
	}
	if r := e.do(c, "GET", "/api/v1/shop/me", "", nil); r.Status != 401 {
		t.Fatalf("me before login: %d", r.Status)
	}
	r := e.shopLogin(c, strings.ToUpper(email))
	if r.Status != 200 || r.Body["customer"].(map[string]any)["email"] != email {
		t.Fatalf("verify: %d %v", r.Status, r.Body)
	}
	if e.shopCookie(c) == "" {
		t.Fatalf("no session cookie; Set-Cookie: %q", r.Header.Values("Set-Cookie"))
	}
	if me := e.do(c, "GET", "/api/v1/shop/me", "", nil); me.Status != 200 || me.Body["customer"].(map[string]any)["name"] != "Linh Trần" {
		t.Fatalf("me: %d %v", me.Status, me.Body)
	}
	var hashes int
	_ = e.d.DB.QueryRow(context.Background(), `SELECT count(*) FROM customer_otps WHERE email = $1 AND code_hash ~ '^[0-9a-f]{64}$'`, email).Scan(&hashes)
	if hashes == 0 {
		t.Fatal("OTP must be stored as a hash")
	}

	// 5 wrong codes: 4 × 400 then 429; the right code no longer works afterwards.
	d := e.client()
	e.do(d, "POST", "/api/v1/shop/auth/otp/request", "", map[string]any{"email": email})
	good := e.otp(email)
	for i := 1; i <= 5; i++ {
		r := e.do(d, "POST", "/api/v1/shop/auth/otp/verify", "", map[string]any{"email": email, "code": wrong(good)})
		if (i < 5 && (r.Status != 400 || errCode(r) != "INVALID_OTP")) || (i == 5 && r.Status != 429) {
			t.Fatalf("wrong code #%d: %d %v", i, r.Status, r.Body)
		}
	}
	if r := e.do(d, "POST", "/api/v1/shop/auth/otp/verify", "", map[string]any{"email": email, "code": good}); r.Status == 200 {
		t.Fatal("a burnt code still signs in")
	}

	// Expired code.
	f := e.client()
	e.do(f, "POST", "/api/v1/shop/auth/otp/request", "", map[string]any{"email": email})
	code := e.otp(email)
	if _, err := e.d.DB.Exec(context.Background(), `UPDATE customer_otps SET expires_at = NOW() - interval '1 minute' WHERE email = $1 AND used_at IS NULL`, email); err != nil {
		t.Fatal(err)
	}
	if r := e.do(f, "POST", "/api/v1/shop/auth/otp/verify", "", map[string]any{"email": email, "code": code}); r.Status != 400 || errCode(r) != "OTP_EXPIRED" {
		t.Fatalf("expired: %d %v", r.Status, r.Body)
	}

	// Logout revokes the token, not just the cookie.
	tok := e.shopCookie(c)
	if r := e.do(c, "POST", "/api/v1/shop/auth/logout", "", nil); r.Status != 204 {
		t.Fatalf("logout: %d", r.Status)
	}
	g := e.client()
	u, _ := url.Parse(e.srv.URL)
	g.Jar.SetCookies(u, []*http.Cookie{{Name: customer.CookieName(false), Value: tok, Path: "/"}})
	if r := e.do(g, "GET", "/api/v1/shop/me", "", nil); r.Status != 401 {
		t.Fatalf("revoked token still works: %d", r.Status)
	}
}

// D7-02 / D7-07: a buyer token on CEO endpoints gets 403; buyers have no route to project data.
func TestD7_02_ShopTokenForbiddenOnAdmin(t *testing.T) {
	w := newCEO(t)
	id := w.create("Orbit CRM", "Teaser 30s")
	c := w.client()
	email := "buyer." + strings.ToLower(uniq("x")[2:]) + "@example.vn"
	if r := w.shopLogin(c, email); r.Status != 200 {
		t.Fatalf("buyer login: %d %v", r.Status, r.Body)
	}
	tok := w.shopCookie(c)
	if tok == "" {
		t.Fatal("no buyer cookie")
	}
	for _, ep := range []struct{ m, p string }{
		{"GET", "/api/v1/projects"}, {"GET", "/api/v1/projects/" + id}, {"POST", "/api/v1/projects/" + id + "/gates/1/decision"},
		{"GET", "/api/v1/admin/products"}, {"POST", "/api/v1/admin/products"}, {"GET", "/api/v1/rate-cards"}, {"GET", "/api/v1/scans"},
		{"GET", "/api/v1/auth/me"}, {"POST", "/api/v1/leads/upwork"},
	} {
		if r := w.do(w.client(), ep.m, ep.p, tok, map[string]any{"action": "select_option", "option_index": 0}); r.Status != 403 || errCode(r) != "FORBIDDEN" {
			t.Fatalf("%s %s with a buyer token: %d %v", ep.m, ep.p, r.Status, r.Body)
		}
	}
	// The CEO bearer token is not a buyer session either.
	if r := w.do(w.client(), "GET", "/api/v1/shop/me", w.token, nil); r.Status != 401 {
		t.Fatalf("admin token on /shop/me: %d", r.Status)
	}
	if w.status(id) != "g1" {
		t.Fatal("project changed")
	}
}

// D7-04: the outbox only sends templates, wipes the OTP after sending, and refuses unknown templates.
func TestD7_04_MailOutbox(t *testing.T) {
	e := setup(t)
	email := "mail." + strings.ToLower(uniq("x")[2:]) + "@example.vn"
	e.do(e.client(), "POST", "/api/v1/shop/auth/otp/request", "", map[string]any{"email": email})
	code := e.otp(email)
	var got []string
	ob := mail.Outbox{DB: e.d.DB, Sender: senderFunc(func(to, subject, body string) error { got = append(got, to+"|"+subject+"|"+body); return nil }),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := ob.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range got {
		found = found || (strings.HasPrefix(m, email+"|") && strings.Contains(m, code))
	}
	if !found {
		t.Fatalf("mail not sent: %v", got)
	}
	var payload string
	_ = e.d.DB.QueryRow(context.Background(), `SELECT payload::text FROM mail_outbox WHERE to_email = $1 ORDER BY id DESC LIMIT 1`, email).Scan(&payload)
	if payload != "{}" {
		t.Fatalf("OTP left in the database after sending: %s", payload)
	}
	if err := mail.Enqueue(context.Background(), e.d.DB, email, "free_text", map[string]string{"body": "hi"}); err == nil {
		t.Fatal("unknown template enqueued")
	}
}

type senderFunc func(to, subject, body string) error

func (f senderFunc) Send(_ context.Context, to, subject, body string) error {
	return f(to, subject, body)
}

// D7-06: only portfolio items marked public reach /public/portfolio; new links start private.
func TestD7_06_PublicPortfolio(t *testing.T) {
	w := newCEO(t)
	u := "https://portfolio.test/pub-" + strings.ToLower(uniq("x")[2:])
	l := w.do(w.c, "POST", "/api/v1/portfolio-links", w.token, map[string]any{"niche": "Real Estate", "title": "Villa reel", "url": u})
	if l.Status != 201 || l.Body["is_public"] != false {
		t.Fatalf("add link: %d %v", l.Status, l.Body)
	}
	public := func() string {
		return strings.Join(func() []string {
			out := []string{}
			for _, it := range w.do(w.client(), "GET", "/api/v1/public/portfolio", "", nil).Body["items"].([]any) {
				out = append(out, it.(map[string]any)["url"].(string))
			}
			return out
		}(), " ")
	}
	if strings.Contains(public(), u) {
		t.Fatal("private link is public")
	}
	id := l.Body["id"].(string)
	if r := w.do(w.c, "PUT", "/api/v1/portfolio-links/"+id+"/public", w.token, map[string]any{"is_public": true}); r.Status != 200 || r.Body["is_public"] != true {
		t.Fatalf("set public: %d %v", r.Status, r.Body)
	}
	if !strings.Contains(public(), u) {
		t.Fatal("public link missing")
	}
	w.do(w.c, "PUT", "/api/v1/portfolio-links/"+id+"/public", w.token, map[string]any{"is_public": false})
	if strings.Contains(public(), u) {
		t.Fatal("unpublished link still public")
	}
	if r := w.do(w.client(), "PUT", "/api/v1/portfolio-links/"+id+"/public", "", map[string]any{"is_public": true}); r.Status != 401 {
		t.Fatalf("anonymous publish: %d", r.Status)
	}
}
