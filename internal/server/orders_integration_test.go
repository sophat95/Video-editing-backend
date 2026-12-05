//go:build integration

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/order"
)

// Wave 8 acceptance (build-plan D8-01..07, QT-08 §6 E3-E9, E11-E12) with a signed fake SePay webhook.

const testWebhookSecret = "whsec_integration_test_secret"

type fakeSource struct{ txns []order.Txn }

func (f *fakeSource) Recent(context.Context) ([]order.Txn, error) { return f.txns, nil }

type shop struct {
	*ceo
	src   *fakeSource
	buyer *http.Client
	email string
	slug  string
}

func newShop(t *testing.T) *shop {
	src := &fakeSource{}
	e := setupWith(t, func(d *Deps) {
		d.Cfg.SepayWebhookSecret = testWebhookSecret
		d.Cfg.SepayBankCode, d.Cfg.SepayAccountNo, d.Cfg.SepayAccountName = "MB", "0123456789", "NGUYEN VAN A"
		d.PaymentSource = src
	})
	c := e.client()
	secret, _ := e.enroll(c)
	tok := e.login(c, secret, time.Now().Add(30*time.Second))
	w := &ceo{env: e, c: c, token: tok, secret: secret, runner: jobs.Runner{DB: e.d.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	s := &shop{ceo: w, src: src, buyer: e.client(), email: "buyer." + strings.ToLower(uniq("x")[2:]) + "@example.vn"}
	s.slug = "glow-text-pack-" + strings.ToLower(uniq("x")[2:])
	id := w.newProduct(s.slug, "plugin", 390000)
	if r := w.upload(id, s.slug, "1.2.0", []byte("PK glow "+s.slug), ""); r.Status != 200 {
		t.Fatalf("upload: %d %v", r.Status, r.Body)
	}
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/status", w.token, map[string]any{"status": "active"}); r.Status != 200 {
		t.Fatalf("open sale: %d %v", r.Status, r.Body)
	}
	if r := e.shopLogin(s.buyer, s.email); r.Status != 200 {
		t.Fatalf("buyer login: %d %v", r.Status, r.Body)
	}
	return s
}

func (s *shop) buy(slug string) resp {
	return s.do(s.buyer, "POST", "/api/v1/shop/orders", "", map[string]any{"product_slug": slug})
}

func (s *shop) newOrder() (code string, id string) {
	s.t.Helper()
	r := s.buy(s.slug)
	if r.Status != 201 {
		s.t.Fatalf("order: %d %v", r.Status, r.Body)
	}
	o := r.Body["order"].(map[string]any)
	return o["code"].(string), o["id"].(string)
}

func sepayID() int64 { return 1_000_000 + rand.Int64N(1<<40) }

func webhookBody(id int64, amount int64, content string) []byte {
	b, _ := json.Marshal(map[string]any{"id": id, "gateway": "MBBank", "transactionDate": time.Now().Format("2006-01-02 15:04:05"),
		"accountNumber": "0123456789", "code": nil, "content": content, "transferType": "in", "transferAmount": amount,
		"accumulated": 0, "subAccount": nil, "referenceCode": "FT" + fmt.Sprint(id), "description": "BankAPINotify " + content})
	return b
}

// hook posts a webhook signed with secret (empty = the test secret) and timestamp offset.
func (s *shop) hook(body []byte, secret string, age time.Duration) resp {
	s.t.Helper()
	if secret == "" {
		secret = testWebhookSecret
	}
	ts := fmt.Sprint(time.Now().Add(-age).Unix())
	req, _ := http.NewRequest("POST", s.srv.URL+"/api/v1/webhooks/sepay", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sepay-Timestamp", ts)
	req.Header.Set("X-Sepay-Signature", order.Sign(secret, ts, body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	out := resp{Status: res.StatusCode, Body: map[string]any{}}
	_ = json.NewDecoder(res.Body).Decode(&out.Body)
	return out
}

func (s *shop) orderStatus(code string) map[string]any {
	s.t.Helper()
	r := s.do(s.buyer, "GET", "/api/v1/shop/orders/"+code, "", nil)
	if r.Status != 200 {
		s.t.Fatalf("get order: %d %v", r.Status, r.Body)
	}
	return r.Body["order"].(map[string]any)
}

func (s *shop) owns(slug string) bool {
	for _, it := range s.do(s.buyer, "GET", "/api/v1/shop/me/products", "", nil).Body["items"].([]any) {
		if it.(map[string]any)["slug"] == slug {
			return true
		}
	}
	return false
}

// D8-01 / AC-01: 390.000đ order, 390.000đ transfer with the code → Đã thanh toán, access, confirmation email.
func TestD8_01_PaidOrderGrantsAccessAndEmails(t *testing.T) {
	s := newShop(t)
	r := s.buy(s.slug)
	if r.Status != 201 {
		t.Fatalf("order: %d %v", r.Status, r.Body)
	}
	o, p := r.Body["order"].(map[string]any), r.Body["payment"].(map[string]any)
	code := o["code"].(string)
	if !strings.HasPrefix(code, "CAO") || o["amount_vnd"] != float64(390000) || o["status_label"] != "Chờ thanh toán" ||
		p["content"] != code || !strings.Contains(p["qr_url"].(string), "amount=390000") || !strings.Contains(p["qr_url"].(string), "addInfo="+code) {
		t.Fatalf("order/payment: %v %v", o, p)
	}
	exp, _ := time.Parse(time.RFC3339, o["expires_at"].(string))
	if d := time.Until(exp); d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("order must hold 24 h (GD-04): %v", d)
	}
	if again := s.buy(s.slug); again.Body["order"].(map[string]any)["code"] != code {
		t.Fatal("a second click must return the same open order")
	}
	if h := s.hook(webhookBody(sepayID(), 390000, "MBVCB.123 "+strings.ToLower(code)+" chuyen tien"), "", 0); h.Status != 200 || h.Body["outcome"] != "paid" {
		t.Fatalf("webhook: %d %v", h.Status, h.Body)
	}
	if st := s.orderStatus(code); st["status"] != "paid" || st["paid_at"] == nil {
		t.Fatalf("order after payment: %v", st)
	}
	if !s.owns(s.slug) {
		t.Fatal("no access after payment")
	}
	var subject string
	if err := s.d.DB.QueryRow(context.Background(), `SELECT payload->>'code' FROM mail_outbox WHERE to_email = $1 AND template = 'order_paid'`, s.email).Scan(&subject); err != nil || subject != code {
		t.Fatalf("confirmation email: %v %q", err, subject)
	}
	if r := s.buy(s.slug); r.Status != 409 || errCode(r) != "ALREADY_OWNED" {
		t.Fatalf("buy again (E6): %d %v", r.Status, r.Body)
	}
	// Another buyer cannot read this order.
	other := s.client()
	s.shopLogin(other, "other."+strings.ToLower(uniq("x")[2:])+"@example.vn")
	if r := s.do(other, "GET", "/api/v1/shop/orders/"+code, "", nil); r.Status != 404 {
		t.Fatalf("other buyer reads the order: %d", r.Status)
	}
}

// D8-02 / E4: 300.000đ for a 390.000đ order → no access, Cần xử lý; the CEO can then confirm by hand.
func TestD8_02_UnderpaidGoesToReview(t *testing.T) {
	s := newShop(t)
	code, id := s.newOrder()
	if h := s.hook(webhookBody(sepayID(), 300000, code), "", 0); h.Body["outcome"] != "underpaid" {
		t.Fatalf("webhook: %v", h.Body)
	}
	st := s.orderStatus(code)
	if st["status"] != "review" || st["received_vnd"] != float64(300000) || s.owns(s.slug) {
		t.Fatalf("underpaid order: %v", st)
	}
	listed := false
	for _, it := range s.do(s.c, "GET", "/api/v1/admin/orders?status=action", s.token, nil).Body["items"].([]any) {
		listed = listed || it.(map[string]any)["code"] == code
	}
	if !listed {
		t.Fatal("Cần xử lý order missing from the admin action list")
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/orders/"+id+"/confirm", s.token, map[string]any{"note": ""}); r.Status != 400 {
		t.Fatalf("confirm without note: %d", r.Status)
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/orders/"+id+"/confirm", s.token, map[string]any{"note": "Khách chuyển thêm 90.000đ"}); r.Status != 200 || r.Body["status"] != "paid" {
		t.Fatalf("confirm: %d %v", r.Status, r.Body)
	}
	if !s.owns(s.slug) {
		t.Fatal("confirmed order has no access")
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/orders/"+id+"/refunded", s.token, map[string]any{"note": "Hoàn 390.000đ ngày 29/11"}); r.Status != 200 || r.Body["status"] != "refunded" {
		t.Fatalf("refunded: %d %v", r.Status, r.Body)
	}
	if s.owns(s.slug) {
		t.Fatal("refunded order keeps access")
	}
	// D9-06: every step is in the append-only order history, CEO actions with who and from where.
	ev := s.do(s.c, "GET", "/api/v1/admin/orders/"+id+"/events", s.token, nil).Body["items"].([]any)
	got := []string{}
	for _, e := range ev {
		m := e.(map[string]any)
		got = append(got, m["action"].(string))
		if strings.HasPrefix(m["action"].(string), "ceo_") && (m["actor"] != "ceo" || m["user_email"] != ownerEmail || m["ip"] == nil || m["note"] == "") {
			t.Fatalf("CEO event without who/where/note: %v", m)
		}
	}
	if strings.Join(got, ",") != "created,payment_underpaid,ceo_confirm,ceo_refunded" {
		t.Fatalf("order history: %v", got)
	}
	if _, err := s.d.DB.Exec(context.Background(), `UPDATE order_events SET note = 'x'`); err == nil {
		t.Fatal("order_events must be append-only")
	}
}

// D8-03 / BR-05 / E7: the same notification twice is processed once; a second transfer for a paid order → Cần hoàn tiền.
func TestD8_03_DuplicateAndSecondPayment(t *testing.T) {
	s := newShop(t)
	code, _ := s.newOrder()
	sid := sepayID()
	body := webhookBody(sid, 390000, code)
	if h := s.hook(body, "", 0); h.Body["outcome"] != "paid" {
		t.Fatalf("first: %v", h.Body)
	}
	if h := s.hook(body, "", 0); h.Status != 200 || h.Body["outcome"] != "duplicate" {
		t.Fatalf("repeat: %d %v", h.Status, h.Body)
	}
	if n := s.count(`SELECT count(*) FROM bank_transactions WHERE sepay_id = $1`, sid); n != 1 {
		t.Fatalf("transactions for one notification: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM mail_outbox WHERE to_email = $1 AND template = 'order_paid'`, s.email); n != 1 {
		t.Fatalf("confirmation emails: %d", n)
	}
	if h := s.hook(webhookBody(sepayID(), 390000, code), "", 0); h.Body["outcome"] != "refund_due" {
		t.Fatalf("second payment: %v", h.Body)
	}
	if st := s.orderStatus(code); st["status"] != "paid" || st["refund_due_vnd"] != float64(390000) {
		t.Fatalf("order after second payment: %v", st)
	}
	found := false
	for _, it := range s.do(s.c, "GET", "/api/v1/admin/bank-transactions?status=action", s.token, nil).Body["items"].([]any) {
		m := it.(map[string]any)
		found = found || (m["status"] == "refund_due" && m["order_code"] == code)
	}
	if !found {
		t.Fatal("Cần hoàn tiền transaction missing from the admin list")
	}
}

// D8-04 / E11: a wrong signature, a stale timestamp or no secret change nothing and leave a security log line.
func TestD8_04_BadSignatureChangesNothing(t *testing.T) {
	s := newShop(t)
	code, _ := s.newOrder()
	sid := sepayID()
	body := webhookBody(sid, 390000, code)
	before := s.count(`SELECT count(*) FROM webhook_log WHERE signature_ok = false`)
	if h := s.hook(body, "whsec_attacker", 0); h.Status != 401 || errCode(h) != "INVALID_SIGNATURE" {
		t.Fatalf("forged: %d %v", h.Status, h.Body)
	}
	if h := s.hook(body, "", 2*time.Hour); h.Status != 401 {
		t.Fatalf("stale timestamp: %d %v", h.Status, h.Body)
	}
	req, _ := http.NewRequest("POST", s.srv.URL+"/api/v1/webhooks/sepay", bytes.NewReader(body))
	if res, _ := http.DefaultClient.Do(req); res == nil || res.StatusCode != 401 {
		t.Fatal("unsigned webhook accepted")
	}
	if st := s.orderStatus(code); st["status"] != "pending" {
		t.Fatalf("order changed by a forged webhook: %v", st)
	}
	if n := s.count(`SELECT count(*) FROM bank_transactions WHERE sepay_id = $1`, sid); n != 0 {
		t.Fatal("forged transaction stored")
	}
	if after := s.count(`SELECT count(*) FROM webhook_log WHERE signature_ok = false`); after-before != 3 {
		t.Fatalf("security log lines: %d", after-before)
	}
	if _, err := s.d.DB.Exec(context.Background(), `DELETE FROM webhook_log`); err == nil {
		t.Fatal("webhook_log must be append-only")
	}
}

// D8-05 / E12: the webhook never came; the reconcile job finds the transfer and opens the order; a rerun changes nothing.
func TestD8_05_ReconcileCatchesLostWebhook(t *testing.T) {
	s := newShop(t)
	code, _ := s.newOrder()
	now := time.Now()
	s.src.txns = []order.Txn{{SepayID: sepayID(), Gateway: "MBBank", AccountNumber: "0123456789", Type: "in", Amount: 390000, Content: code + " thanh toan", At: &now}}
	r := s.do(s.c, "POST", "/api/v1/admin/payments/reconcile", s.token, nil)
	if r.Status != 200 || r.Body["outcomes"].(map[string]any)["paid"] != float64(1) {
		t.Fatalf("reconcile: %d %v", r.Status, r.Body)
	}
	if st := s.orderStatus(code); st["status"] != "paid" || !s.owns(s.slug) {
		t.Fatalf("order after reconcile: %v", st)
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/payments/reconcile", s.token, nil); r.Body["outcomes"].(map[string]any)["duplicate"] != float64(1) {
		t.Fatalf("rerun: %v", r.Body)
	}
}

// D8-06 / E8 / E9: an order past 24 h becomes Hết hạn; a late payment of the right amount still opens it.
func TestD8_06_ExpiredThenLatePayment(t *testing.T) {
	s := newShop(t)
	code, id := s.newOrder()
	if _, err := s.d.DB.Exec(context.Background(), `UPDATE orders SET expires_at = NOW() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := NewOrderService(s.d).ExpireDue(context.Background()); err != nil || n < 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if st := s.orderStatus(code); st["status"] != "expired" || st["status_label"] != "Hết hạn" {
		t.Fatalf("expired: %v", st)
	}
	fresh := s.buy(s.slug).Body["order"].(map[string]any)["code"]
	if fresh == code {
		t.Fatal("an expired order must not be reused")
	}
	if h := s.hook(webhookBody(sepayID(), 390000, code), "", 0); h.Body["outcome"] != "paid" {
		t.Fatalf("late payment: %v", h.Body)
	}
	if st := s.orderStatus(code); st["status"] != "paid" || !s.owns(s.slug) {
		t.Fatalf("late exact payment must open the order (GD-04): %v", st)
	}
}

// D8-07 / E3: a transfer without an order code waits in Chờ đối soát tay; the CEO assigns it to the order.
func TestD8_07_UnmatchedTransferManualAssign(t *testing.T) {
	s := newShop(t)
	code, _ := s.newOrder()
	if h := s.hook(webhookBody(sepayID(), 390000, "NGUYEN VAN A chuyen tien"), "", 0); h.Body["outcome"] != "unmatched" {
		t.Fatalf("webhook: %v", h.Body)
	}
	var txnID float64
	for _, it := range s.do(s.c, "GET", "/api/v1/admin/bank-transactions?status=action", s.token, nil).Body["items"].([]any) {
		m := it.(map[string]any)
		if m["status"] == "unmatched" && strings.Contains(m["content"].(string), "NGUYEN VAN A") {
			txnID = m["id"].(float64)
		}
	}
	if txnID == 0 {
		t.Fatal("unmatched transfer missing from Chờ đối soát tay")
	}
	if s.orderStatus(code)["status"] != "pending" {
		t.Fatal("an unmatched transfer must not touch any order")
	}
	path := fmt.Sprintf("/api/v1/admin/bank-transactions/%d/resolve", int64(txnID))
	if r := s.do(s.c, "POST", path, s.token, map[string]any{"order_code": code, "note": "Khách gửi ảnh chuyển khoản qua email"}); r.Status != 200 || r.Body["status"] != "matched" {
		t.Fatalf("assign: %d %v", r.Status, r.Body)
	}
	if st := s.orderStatus(code); st["status"] != "paid" || !s.owns(s.slug) {
		t.Fatalf("order after manual assign: %v", st)
	}
	if r := s.do(s.c, "POST", path, s.token, map[string]any{"note": "lần 2"}); r.Status != 409 {
		t.Fatalf("resolve twice: %d", r.Status)
	}
}
