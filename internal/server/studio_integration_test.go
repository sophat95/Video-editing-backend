//go:build integration

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/studio"
)

// Wave 15 acceptance (build-plan D15-01..05) on the server side; scanning and packaging run in
// apps/desktop/test/studio.test.js and the wave 15 E2E.

func (m *memMultipart) PresignGet(_ context.Context, key string) (string, error) {
	return "http://mem/" + key, nil
}

type studioEnv struct {
	*agentEnv
	tok string
	svc *studio.Service
}

func newStudioEnv(t *testing.T) *studioEnv {
	a := newAgentEnv(t)
	for _, q := range []string{`UPDATE agent_jobs SET status = 'failed', lease_until = NULL WHERE status IN ('queued', 'running')`,
		`UPDATE studio_reports SET status = 'decided' WHERE status IN ('waiting', 'presented', 'failed')`} {
		if _, err := a.d.DB.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	tok, _ := a.pair("KHOA-PC")
	return &studioEnv{agentEnv: a, tok: tok, svc: NewStudioService(a.d)}
}

func (e *studioEnv) tick() {
	e.t.Helper()
	if err := e.svc.Tick(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		e.t.Fatal(err)
	}
}

func (e *studioEnv) agentJob(kind string) (string, map[string]any) {
	e.t.Helper()
	n := e.next(e.tok, 1)
	if n.Status != 200 {
		e.t.Fatalf("agent next: %d %v", n.Status, n.Body)
	}
	j := n.Body["job"].(map[string]any)
	if j["kind"] != kind {
		e.t.Fatalf("kind %v want %s", j["kind"], kind)
	}
	return j["id"].(string), j["input"].(map[string]any)
}

func (e *studioEnv) finish(jobID string, body map[string]any) {
	e.t.Helper()
	if r := e.do(e.client(), "POST", "/api/v1/agent/jobs/"+jobID+"/result", e.tok, body); r.Status != 200 {
		e.t.Fatalf("agent result: %d %v", r.Status, r.Body)
	}
}

func (e *studioEnv) report(id string) map[string]any {
	e.t.Helper()
	r := e.do(e.c, "GET", "/api/v1/studio/reports/"+id, e.token, nil)
	if r.Status != 200 {
		e.t.Fatalf("report: %d %v", r.Status, r.Body)
	}
	return r.Body
}

func (e *studioEnv) open(gate int) map[string]any {
	e.t.Helper()
	for _, x := range e.do(e.c, "GET", "/api/v1/studio", e.token, nil).Body["reports"].([]any) {
		if r := x.(map[string]any); r["gate"] == float64(gate) && r["status"] == "presented" {
			return e.report(r["id"].(string))
		}
	}
	e.t.Fatalf("no presented S%d report", gate)
	return nil
}

func (e *studioEnv) decide(id string, body map[string]any) resp {
	return e.do(e.c, "POST", "/api/v1/studio/reports/"+id+"/decision", e.token, body)
}

func TestD15_StudioS1ToS4(t *testing.T) {
	e := newStudioEnv(t)
	slug := "glow-text-pack-" + strings.ToLower(uniq("x"))[2:8]
	name := strings.ReplaceAll(slug, "-", " ")
	// S1: the agent lists the CEO's product folder.
	r := e.do(e.c, "POST", "/api/v1/studio/scans", e.token, map[string]any{})
	if r.Status != 200 || r.Body["status"] != "waiting" {
		t.Fatalf("scan: %d %v", r.Status, r.Body)
	}
	if r2 := e.do(e.c, "POST", "/api/v1/studio/scans", e.token, map[string]any{}); r2.Status != 409 {
		t.Fatalf("second scan while one waits: %d", r2.Status)
	}
	jobID, _ := e.agentJob("scan_assets")
	e.finish(jobID, map[string]any{"status": "done", "result": map[string]any{"candidates": []any{
		map[string]any{"folder": `D:\Products\glow`, "name": name, "type": "plugin", "software": "After Effects", "files": 1, "third_party": []any{}},
		map[string]any{"folder": `D:\Products\promo`, "name": "promo pack", "type": "template", "files": 2,
			"third_party": []any{map[string]any{"file": "Envato License.txt", "reason": "giấy phép của bên bán: Envato"}}}}}})
	e.tick()
	s1 := e.open(1)
	txt := fmt.Sprint(s1["payload"])
	if !strings.Contains(txt, "Bị loại: có thành phần của bên thứ ba") || !strings.Contains(txt, "giấy phép của bên bán: Envato") || s1["payload"].(map[string]any)["option_count"] != float64(1) {
		t.Fatalf("D15-01: %s", txt)
	}
	if r := e.decide(s1["id"].(string), map[string]any{"action": "select_option", "option_index": 1}); r.Status != 400 {
		t.Fatalf("rejected card must not be selectable: %d", r.Status)
	}
	if r := e.decide(s1["id"].(string), map[string]any{"action": "select_option", "option_index": 0, "price_vnd": 450000}); r.Status != 200 {
		t.Fatalf("S1: %d %v", r.Status, r.Body)
	}
	// S2: package_product → zip on the store (as the agent's multipart upload would leave it).
	jobID, in := e.agentJob("package_product")
	if in["slug"] != slug || in["type"] != "plugin" || in["source"] != `D:\Products\glow` {
		t.Fatalf("package input: %v", in)
	}
	zip := []byte("PK fake zip " + slug)
	sum := sha256.Sum256(zip)
	key := "studio/" + slug + "/" + slug + "-v1.0.0.zip"
	e.store.Put(context.Background(), key, zip, "application/zip")
	e.finish(jobID, map[string]any{"status": "done", "result": map[string]any{"files": []string{"glow.jsx", "README.md"},
		"zip":   map[string]any{"name": slug + "-v1.0.0.zip", "key": key, "size_bytes": len(zip), "sha256": hex.EncodeToString(sum[:])},
		"tests": []any{map[string]any{"name": "chạy thử glow.jsx", "ok": true, "detail": "chạy trên After Effects 2025 (25.2)"}}, "tested_on": "After Effects 2025 (25.2)"}})
	e.tick()
	s2 := e.open(2)
	if !strings.Contains(fmt.Sprint(s2["payload"]), "After Effects 2025 (25.2)") {
		t.Fatalf("D15-04: %v", s2["payload"])
	}
	if r := e.decide(s2["id"].(string), map[string]any{"action": "approve"}); r.Status != 200 {
		t.Fatalf("S2: %d %v", r.Status, r.Body)
	}
	if got, ok := e.d.Products.(*memStore).get(slug + "/" + slug + "-v1.0.0.zip"); !ok || got != string(zip) {
		t.Fatal("zip not copied to the products bucket")
	}
	var pid, status, tested string
	if err := e.d.DB.QueryRow(context.Background(), `SELECT p.id::text, p.status, v.tested_on FROM products p JOIN product_versions v ON v.product_id = p.id
		WHERE p.slug = $1 AND v.status = 'ready'`, slug).Scan(&pid, &status, &tested); err != nil {
		t.Fatal(err)
	}
	if status != "draft" || tested != "After Effects 2025 (25.2)" {
		t.Fatalf("catalog: %s %s", status, tested)
	}
	// D15-02: while S3 waits nothing is on sale; approving S3 still leaves a draft; only the CEO publishes.
	s3 := e.open(3)
	pub := e.do(e.client(), "GET", "/api/v1/public/products", "", nil)
	if strings.Contains(fmt.Sprint(pub.Body), slug) {
		t.Fatal("D15-02: product visible before the CEO publishes")
	}
	page := "Glow Text Pack\n\nEdited by the CEO."
	if r := e.decide(s3["id"].(string), map[string]any{"action": "approve", "drafts": map[string]string{"page": page}}); r.Status != 200 {
		t.Fatalf("S3: %d %v", r.Status, r.Body)
	}
	var desc string
	_ = e.d.DB.QueryRow(context.Background(), `SELECT status || '|' || description FROM products WHERE id = $1`, pid).Scan(&desc)
	if desc != "draft|"+page {
		t.Fatalf("after S3: %q", desc)
	}
	var item string
	_ = e.d.DB.QueryRow(context.Background(), `SELECT id::text FROM studio_items WHERE slug = $1`, slug).Scan(&item)
	if r := e.do(e.c, "POST", "/api/v1/studio/items/"+item+"/launch", e.token, nil); r.Status != 409 || errCode(r) != "PRODUCT_NOT_ACTIVE" {
		t.Fatalf("launch before sale: %d %v", r.Status, r.Body)
	}
	if r := e.do(e.c, "POST", "/api/v1/admin/products/"+pid+"/status", e.token, map[string]any{"status": "active"}); r.Status != 200 {
		t.Fatalf("CEO publishes: %d %v", r.Status, r.Body)
	}
	// S4
	r = e.do(e.c, "POST", "/api/v1/studio/items/"+item+"/launch", e.token, nil)
	if r.Status != 200 || !strings.Contains(fmt.Sprint(r.Body["payload"]), "/san-pham/"+slug) {
		t.Fatalf("S4: %d %v", r.Status, r.Body)
	}
	if r := e.decide(r.Body["id"].(string), map[string]any{"action": "approve"}); r.Status != 200 {
		t.Fatalf("S4 approve: %d %v", r.Status, r.Body)
	}
	var st string
	_ = e.d.DB.QueryRow(context.Background(), `SELECT status FROM studio_items WHERE id = $1`, item).Scan(&st)
	if st != "launched" {
		t.Fatalf("item status %s", st)
	}
}

// D15-05: the weekly report lists the week's problem orders; nothing is sent or refunded.
func TestD15_WeeklyS5(t *testing.T) {
	e := newStudioEnv(t)
	ctx := context.Background()
	sfx := strings.ToLower(uniq("w"))[2:8]
	var cust, prod string
	if err := e.d.DB.QueryRow(ctx, `INSERT INTO customers (email, email_verified_at) VALUES ($1, NOW()) RETURNING id::text`, "buyer-"+sfx+"@example.com").Scan(&cust); err != nil {
		t.Fatal(err)
	}
	if err := e.d.DB.QueryRow(ctx, `INSERT INTO products (slug, name, type, price_vnd, status) VALUES ($1, 'Glow', 'plugin', 390000, 'active') RETURNING id::text`, "weekly-"+sfx).Scan(&prod); err != nil {
		t.Fatal(err)
	}
	review, refund := "CAOR"+sfx, "CAOF"+sfx
	for _, q := range []struct {
		code, status    string
		received, extra int
	}{{review, "review", 300000, 0}, {refund, "paid", 780000, 390000}} {
		if _, err := e.d.DB.Exec(ctx, `INSERT INTO orders (code, customer_id, product_id, amount_vnd, received_vnd, refund_due_vnd, status, expires_at) VALUES ($1,$2,$3,390000,$4,$5,$6,NOW()+interval '1 day')`,
			q.code, cust, prod, q.received, q.extra, q.status); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.d.DB.Exec(ctx, `INSERT INTO bank_transactions (sepay_id, source, amount_vnd, content, transaction_at, status) VALUES ($1, 'webhook', 125000, 'chuyen khoan khong ma', NOW(), 'unmatched')`,
		time.Now().UnixNano()%1_000_000_000_000); err != nil {
		t.Fatal(err)
	}
	var mailBefore int
	_ = e.d.DB.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&mailBefore)
	r := e.do(e.c, "POST", "/api/v1/studio/weekly", e.token, nil)
	txt := fmt.Sprint(r.Body["payload"])
	if r.Status != 200 || !strings.Contains(txt, review) || !strings.Contains(txt, refund) || !strings.Contains(txt, "chuyen khoan khong ma") ||
		!strings.Contains(txt, "Nháp trả lời đơn "+review) || !strings.Contains(txt, "390.000đ") {
		t.Fatalf("D15-05: %d %s", r.Status, txt)
	}
	if r2 := e.decide(r.Body["id"].(string), map[string]any{"action": "approve"}); r2.Status != 200 {
		t.Fatalf("S5 approve: %d %v", r2.Status, r2.Body)
	}
	var mailAfter int
	var st string
	_ = e.d.DB.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&mailAfter)
	_ = e.d.DB.QueryRow(ctx, `SELECT status FROM orders WHERE code = $1`, refund).Scan(&st)
	if mailAfter != mailBefore || st != "paid" {
		t.Fatal("D15-05: nothing sent, nothing refunded automatically")
	}
}
