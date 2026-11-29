//go:build integration

package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Wave 5 acceptance (build-plan D5-02, D5-03, QT-03 AC-02..04) against the real router and PostgreSQL.

func (w *ceo) createNiche(client, niche, job string, budget float64) string {
	w.t.Helper()
	r := w.do(w.c, "POST", "/api/v1/projects", w.token, map[string]any{"client": client, "niche": niche, "job": job, "budget_usd": budget})
	if r.Status != 201 {
		w.t.Fatalf("create: %d %v", r.Status, r.Body)
	}
	id := r.Body["id"].(string)
	w.drain()
	if d := w.decide(id, 1, opt(0)); d.Status != 200 {
		w.t.Fatalf("gate 1: %d %v", d.Status, d.Body)
	}
	w.drain()
	if s := w.status(id); s != "g2" {
		w.t.Fatalf("status %s, want g2", s)
	}
	return id
}

func (w *ceo) gate2(id string) map[string]any {
	w.t.Helper()
	r := w.do(w.c, "GET", "/api/v1/projects/"+id+"/gates/2", w.token, nil)
	if r.Status != 200 {
		w.t.Fatalf("gate 2 report: %d %v", r.Status, r.Body)
	}
	return r.Body["payload"].(map[string]any)
}

func (w *ceo) store() *memStore { return w.d.Store.(*memStore) }

// D5-01 end to end: a Real Estate job gets 3 code-computed prices inside the package range, Rush = Standard + 35%.
func TestD5_01_RealEstateGate2Prices(t *testing.T) {
	w := newCEO(t)
	id := w.createNiche("Harbor Homes", "Real Estate", "Drone flythrough 4 listings", 400)
	p := w.gate2(id)
	tiers := p["tiers"].([]any)
	if len(tiers) != 3 || p["needs_manual_price"] != false || p["package_name"] != "Real Estate 3D/VFX" {
		t.Fatalf("payload: %v", p)
	}
	std := tiers[0].(map[string]any)["price"].(float64)
	pro := tiers[1].(map[string]any)["price"].(float64)
	rush := tiers[2].(map[string]any)["price"].(float64)
	if std < 250 || std > 600 || pro <= std || pro > 600 || rush != float64(int(std*1.35+0.5)) {
		t.Fatalf("prices std %v pro %v rush %v", std, pro, rush)
	}
	if int(p["option_count"].(float64)) != 3 || !strings.Contains(fmt.Sprint(p["sections"]), "không do AI đặt") {
		t.Fatalf("report shape: %v", p)
	}
}

// D5-02 / AC-02: Talking Head has no package, so no number is set and the CEO must type the price.
func TestD5_02_NoStandardPriceManualEntry(t *testing.T) {
	w := newCEO(t)
	id := w.createNiche("Voxly", "Talking Head", "Podcast clips x10", 300)
	p := w.gate2(id)
	if p["needs_manual_price"] != true {
		t.Fatalf("needs_manual_price: %v", p)
	}
	for _, tr := range p["tiers"].([]any) {
		if tr.(map[string]any)["price"] != nil {
			t.Fatalf("a price was set without a rate card: %v", tr)
		}
	}
	if !strings.Contains(fmt.Sprint(p["sections"]), "Chưa có giá chuẩn") {
		t.Fatal("report must say Chưa có giá chuẩn")
	}
	if r := w.decide(id, 2, opt(0)); r.Status != 422 || errCode(r) != "PRICE_NOT_DEFINED" {
		t.Fatalf("select without manual price: %d %v", r.Status, r.Body)
	}
	for _, bad := range []any{0, -5, 1e12} {
		if r := w.decide(id, 2, map[string]any{"action": "select_option", "option_index": 0, "manual_price_usd": bad}); r.Status != 400 {
			t.Fatalf("manual price %v: %d %v", bad, r.Status, r.Body)
		}
	}
	if w.status(id) != "g2" {
		t.Fatal("rejected selections must keep Gate 2 open")
	}
	r := w.decide(id, 2, map[string]any{"action": "select_option", "option_index": 0, "manual_price_usd": 350})
	if r.Status != 200 || r.Body["status"] != "client" {
		t.Fatalf("select with manual price: %d %v", r.Status, r.Body)
	}
	pr := w.do(w.c, "GET", "/api/v1/projects/"+id+"/proposal", w.token, nil)
	if pr.Body["manual_price"] != true || pr.Body["price_usd"] != float64(350) || !strings.Contains(pr.Body["final"].(string), "$350 / video") {
		t.Fatalf("proposal: %v", pr.Body)
	}
}

// D5-03 / AC-03..04: choosing package 2 stores the CEO's edited text in DB + MinIO, and nothing is sent.
func TestD5_03_SelectPackageStoresFinalProposal(t *testing.T) {
	w := newCEO(t)
	link := "https://portfolio.test/re-" + uniq("x")[2:]
	if r := w.do(w.c, "POST", "/api/v1/portfolio-links", w.token, map[string]any{"niche": "Real Estate", "title": "Villa reel", "url": link}); r.Status != 201 {
		t.Fatalf("add link: %d %v", r.Status, r.Body)
	}
	id := w.createNiche("Harbor Homes", "Real Estate", "Drone flythrough 4 listings", 450)
	p := w.gate2(id)
	if !strings.Contains(p["draft"].(string), link) || !strings.Contains(p["draft"].(string), "{{PRICE}}") {
		t.Fatalf("draft must carry the niche link and the price placeholder: %s", p["draft"])
	}
	if r := w.do(w.c, "GET", "/api/v1/projects/"+id+"/proposal", w.token, nil); r.Status != 200 || r.Body["final"] != nil {
		t.Fatalf("proposal before choice: %d %v", r.Status, r.Body)
	}
	pro := p["tiers"].([]any)[1].(map[string]any)["price"].(float64)
	edited := "Hi Harbor team,\n\nEdited by the CEO.\nPrice: {{PRICE}}\n"

	w.store().fail = true
	if r := w.decide(id, 2, map[string]any{"action": "select_option", "option_index": 1, "proposal_text": edited}); r.Status != 503 || errCode(r) != "STORAGE_UNAVAILABLE" {
		t.Fatalf("store down: %d %v", r.Status, r.Body)
	}
	if w.status(id) != "g2" {
		t.Fatal("a failed save must not move the project")
	}
	w.store().fail = false

	r := w.decide(id, 2, map[string]any{"action": "select_option", "option_index": 1, "proposal_text": edited})
	if r.Status != 200 || r.Body["status"] != "client" {
		t.Fatalf("select package 2: %d %v", r.Status, r.Body)
	}
	pr := w.do(w.c, "GET", "/api/v1/projects/"+id+"/proposal", w.token, nil).Body
	key, _ := pr["s3_key"].(string)
	want := fmt.Sprintf("$%d / video", int(pro))
	if pr["package"] != "Pro" || pr["price_usd"] != pro || pr["manual_price"] != false || !strings.HasSuffix(key, "/05_delivery/proposal_final.md") ||
		!strings.Contains(pr["final"].(string), "Edited by the CEO") || !strings.Contains(pr["final"].(string), want) || pr["download_url"] == "" {
		t.Fatalf("proposal after choice: %v", pr)
	}
	file, ok := w.store().get(key)
	if !ok || !strings.Contains(file, "Edited by the CEO") || !strings.Contains(file, want) || strings.Contains(file, "{{PRICE}}") {
		t.Fatalf("MinIO file %q: %q", key, file)
	}
	proj := w.do(w.c, "GET", "/api/v1/projects/"+id, w.token, nil).Body["project"].(map[string]any)
	if !strings.HasPrefix(fmt.Sprint(proj["package"]), "Pro · ") {
		t.Fatalf("project package: %v", proj["package"])
	}
	if n := w.count(`SELECT count(*) FROM project_events WHERE project_id = $1 AND kind = 'proposal_final'`, id); n != 1 {
		t.Fatalf("proposal_final events: %d", n)
	}
	// BR-07: the only outbound clients in the code are AI, lead sources and MinIO; nothing sends mail or messages.
	if n := w.count(`SELECT count(*) FROM project_events WHERE project_id = $1 AND kind IN ('sent', 'email_sent')`, id); n != 0 {
		t.Fatal("something was sent")
	}
}

// Request changes at Gate 2 stores a new proposal for attempt 2; the newest one is the one finalized.
func TestGate2RequestChangesNewProposal(t *testing.T) {
	w := newCEO(t)
	id := w.createNiche("Orbit CRM", "UI Motion", "SaaS teaser 45s", 1500)
	if r := w.decide(id, 2, map[string]any{"action": "request_changes", "note": "Ngắn hơn"}); r.Status != 200 {
		t.Fatalf("request_changes: %d %v", r.Status, r.Body)
	}
	w.drain()
	if n := w.count(`SELECT count(*) FROM proposals WHERE project_id = $1`, id); n != 2 {
		t.Fatalf("proposals: %d, want 2", n)
	}
	if r := w.decide(id, 2, opt(0)); r.Status != 200 {
		t.Fatalf("select: %d %v", r.Status, r.Body)
	}
	if n := w.count(`SELECT count(*) FROM proposals WHERE project_id = $1 AND attempt = 2 AND finalized_at IS NOT NULL`, id); n != 1 {
		t.Fatal("attempt 2 must be the finalized proposal")
	}
}

// Rate cards and portfolio links: validation, one package per niche, MFA session required.
func TestRateCardsAndLinks(t *testing.T) {
	w := newCEO(t)
	list := w.do(w.c, "GET", "/api/v1/rate-cards", w.token, nil)
	if list.Status != 200 || len(list.Body["items"].([]any)) < 3 {
		t.Fatalf("seeded cards: %d %v", list.Status, list.Body)
	}
	name := uniq("Gói thử")
	bad := map[string]any{"name": name, "unit": "video", "price_low": 500, "price_high": 100, "standard_days": 5, "pro_days": 7, "rush_rate": 0.35}
	if r := w.do(w.c, "POST", "/api/v1/rate-cards", w.token, bad); r.Status != 400 || errCode(r) != "INVALID_RATE_CARD" {
		t.Fatalf("price_high < price_low: %d %v", r.Status, r.Body)
	}
	bad["price_high"] = 900
	bad["niche"] = "Real Estate"
	if r := w.do(w.c, "POST", "/api/v1/rate-cards", w.token, bad); r.Status != 409 || errCode(r) != "NICHE_TAKEN" {
		t.Fatalf("second card for a niche: %d %v", r.Status, r.Body)
	}
	delete(bad, "niche")
	r := w.do(w.c, "POST", "/api/v1/rate-cards", w.token, bad)
	if r.Status != 201 {
		t.Fatalf("create card: %d %v", r.Status, r.Body)
	}
	cid := r.Body["id"].(string)
	t.Cleanup(func() { _, _ = w.d.DB.Exec(context.Background(), `DELETE FROM rate_cards WHERE id = $1`, cid) })
	bad["price_low"] = 300
	if u := w.do(w.c, "PUT", "/api/v1/rate-cards/"+cid, w.token, bad); u.Status != 200 || u.Body["price_low"] != float64(300) {
		t.Fatalf("update card: %d %v", u.Status, u.Body)
	}
	for _, l := range []map[string]any{{"niche": "Real Estate", "title": "x", "url": "javascript:alert(1)"}, {"niche": "Wedding", "title": "x", "url": "https://a.test"}} {
		if r := w.do(w.c, "POST", "/api/v1/portfolio-links", w.token, l); r.Status != 400 {
			t.Fatalf("bad link %v: %d", l, r.Status)
		}
	}
	l := w.do(w.c, "POST", "/api/v1/portfolio-links", w.token, map[string]any{"niche": "UI Motion", "title": "Reel", "url": "https://p.test/" + cid})
	if l.Status != 201 {
		t.Fatalf("add link: %d %v", l.Status, l.Body)
	}
	if d := w.do(w.c, "DELETE", "/api/v1/portfolio-links/"+l.Body["id"].(string), w.token, nil); d.Status != 204 {
		t.Fatalf("delete link: %d", d.Status)
	}
	for _, path := range []string{"/api/v1/rate-cards", "/api/v1/portfolio-links"} {
		if r := w.do(w.client(), "GET", path, "", nil); r.Status != 401 {
			t.Fatalf("%s without token: %d", path, r.Status)
		}
	}
}
