//go:build integration

package server

import (
	"context"
	"strings"
	"testing"
)

// Wave 9 acceptance (build-plan D9-01..05, QT-08 AC-01/AC-02, E1, E10, GD-05, GD-06, BR-08).

func (s *shop) pay(slug string) string {
	s.t.Helper()
	r := s.buy(slug)
	if r.Status != 201 {
		s.t.Fatalf("order %s: %d %v", slug, r.Status, r.Body)
	}
	o := r.Body["order"].(map[string]any)
	if h := s.hook(webhookBody(sepayID(), int64(o["amount_vnd"].(float64)), o["code"].(string)), "", 0); h.Body["outcome"] != "paid" {
		s.t.Fatalf("pay: %v", h.Body)
	}
	return o["code"].(string)
}

func (s *shop) mine(slug string) map[string]any {
	s.t.Helper()
	for _, it := range s.do(s.buyer, "GET", "/api/v1/shop/me/products", "", nil).Body["items"].([]any) {
		if m := it.(map[string]any); m["slug"] == slug {
			return m
		}
	}
	s.t.Fatalf("%s not in Sản phẩm của tôi", slug)
	return nil
}

func (s *shop) download(slug string) resp {
	return s.do(s.buyer, "POST", "/api/v1/shop/me/products/"+slug+"/download", "", nil)
}

func (s *shop) productID(slug string) string {
	for _, it := range s.do(s.c, "GET", "/api/v1/admin/products", s.token, nil).Body["items"].([]any) {
		if m := it.(map[string]any); m["slug"] == slug {
			return m["id"].(string)
		}
	}
	s.t.Fatalf("no product %s", slug)
	return ""
}

// D9-01 / D9-03: after payment the product is in "Sản phẩm của tôi" and downloads; each click is a new 24 h link.
func TestD9_01_03_DownloadAfterPayment(t *testing.T) {
	s := newShop(t)
	s.pay(s.slug)
	m := s.mine(s.slug)
	if m["download_version"] != "1.2.0" || m["purchased_version"] != "1.2.0" || m["has_update"] != false {
		t.Fatalf("owned: %v", m)
	}
	d := s.download(s.slug)
	file := s.slug + "-v1.2.0.zip"
	if d.Status != 200 || d.Body["version"] != "1.2.0" || d.Body["file_name"] != file ||
		!strings.Contains(d.Body["url"].(string), s.slug+"/"+file) || !strings.Contains(d.Body["url"].(string), "X-Amz-Expires=86400") {
		t.Fatalf("download: %d %v", d.Status, d.Body)
	}
	if again := s.download(s.slug); again.Status != 200 {
		t.Fatalf("second link: %d", again.Status)
	}
	if n := s.count(`SELECT count(*) FROM downloads d JOIN customers c ON c.id = d.customer_id WHERE c.email = $1`, s.email); n != 2 {
		t.Fatalf("download log rows: %d", n)
	}
	// BR-11: taking the product off sale keeps the buyer's download.
	pid := s.productID(s.slug)
	s.do(s.c, "POST", "/api/v1/admin/products/"+pid+"/status", s.token, map[string]any{"status": "inactive"})
	if r := s.download(s.slug); r.Status != 200 {
		t.Fatalf("download after Ngừng bán: %d %v", r.Status, r.Body)
	}
}

// D9-02 / E1: someone who has not bought cannot get a link.
func TestD9_02_NotOwnedRefused(t *testing.T) {
	s := newShop(t)
	if r := s.download(s.slug); r.Status != 403 || errCode(r) != "NOT_OWNED" {
		t.Fatalf("not owned: %d %v", r.Status, r.Body)
	}
	if r := s.do(s.client(), "POST", "/api/v1/shop/me/products/"+s.slug+"/download", "", nil); r.Status != 401 {
		t.Fatalf("signed out: %d", r.Status)
	}
	// Refunded: access withdrawn.
	code := s.pay(s.slug)
	var id string
	_ = s.d.DB.QueryRow(context.Background(), `SELECT id::text FROM orders WHERE code = $1`, code).Scan(&id)
	s.do(s.c, "POST", "/api/v1/admin/orders/"+id+"/refunded", s.token, map[string]any{"note": "Hoàn tiền test"})
	if r := s.download(s.slug); r.Status != 403 {
		t.Fatalf("refunded order still downloads: %d", r.Status)
	}
}

// D9-05 / GD-06: 1.3.0 is a free update for a 1.x buyer ("Có bản mới"); 2.0.0 is not.
func TestD9_05_FreeUpdatesSameMajor(t *testing.T) {
	s := newShop(t)
	s.pay(s.slug)
	pid := s.productID(s.slug)
	s.download(s.slug)
	if r := s.upload(pid, s.slug, "1.3.0", []byte("PK glow 1.3 "+s.slug), ""); r.Status != 200 {
		t.Fatalf("upload 1.3.0: %v", r.Body)
	}
	if m := s.mine(s.slug); m["has_update"] != true || m["download_version"] != "1.3.0" || m["last_downloaded"] != "1.2.0" {
		t.Fatalf("after 1.3.0: %v", m)
	}
	if r := s.upload(pid, s.slug, "2.0.0", []byte("PK glow 2.0 "+s.slug), ""); r.Status != 200 {
		t.Fatalf("upload 2.0.0: %v", r.Body)
	}
	m := s.mine(s.slug)
	if m["download_version"] != "1.3.0" || m["new_major"] != "2.0.0" {
		t.Fatalf("after 2.0.0: %v", m)
	}
	if d := s.download(s.slug); d.Body["version"] != "1.3.0" {
		t.Fatalf("a 1.x buyer must get 1.3.0, got %v", d.Body["version"])
	}
	if m := s.mine(s.slug); m["has_update"] != false {
		t.Fatalf("after downloading 1.3.0: %v", m)
	}
}

// D9-04 / BR-08: a course purchase gives an HV- code on the page and in the email; the CEO finds it and marks joined.
func TestD9_04_StudentCode(t *testing.T) {
	s := newShop(t)
	course := "khoa-blender-" + strings.ToLower(uniq("x")[2:])
	cid := s.newProduct(course, "course", 1290000)
	s.do(s.c, "PUT", "/api/v1/admin/products/"+cid, s.token, map[string]any{"name": "Dựng Real Estate 3D với Blender", "price_vnd": 1290000,
		"group_link": "https://facebook.com/groups/cao-blender"})
	s.do(s.c, "PUT", "/api/v1/admin/products/"+cid+"/lessons", s.token, map[string]any{"items": []map[string]any{{"title": "Bài 1", "video_url": "https://youtu.be/x"}}})
	if r := s.do(s.c, "POST", "/api/v1/admin/products/"+cid+"/status", s.token, map[string]any{"status": "active"}); r.Status != 200 {
		t.Fatalf("open course: %v", r.Body)
	}
	s.pay(course)
	m := s.mine(course)
	code, _ := m["student_code"].(string)
	if !strings.HasPrefix(code, "HV-") || m["group_link"] != "https://facebook.com/groups/cao-blender" || m["joined_group_at"] != nil || m["download_version"] != nil {
		t.Fatalf("owned course: %v", m)
	}
	if r := s.download(course); r.Status != 409 || errCode(r) != "NOT_DOWNLOADABLE" {
		t.Fatalf("course download: %d %v", r.Status, r.Body)
	}
	var mailed string
	_ = s.d.DB.QueryRow(context.Background(), `SELECT payload->>'student' FROM mail_outbox WHERE to_email = $1 AND template = 'order_paid_course'`, s.email).Scan(&mailed)
	if mailed != code {
		t.Fatalf("email student code %q, page %q", mailed, code)
	}
	list := s.do(s.c, "GET", "/api/v1/admin/students?status=waiting&q="+strings.ToLower(code), s.token, nil).Body["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["email"] != s.email {
		t.Fatalf("admin search: %v", list)
	}
	r := s.do(s.c, "POST", "/api/v1/admin/students/"+code+"/joined", s.token, nil)
	if r.Status != 200 || r.Body["joined_group_at"] == nil || r.Body["joined_by"] != ownerEmail {
		t.Fatalf("mark joined: %d %v", r.Status, r.Body)
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/students/"+code+"/joined", s.token, nil); r.Status != 409 {
		t.Fatalf("join twice: %d", r.Status)
	}
	if r := s.do(s.c, "POST", "/api/v1/admin/students/HV-99999/joined", s.token, nil); r.Status != 404 {
		t.Fatalf("unknown code: %d", r.Status)
	}
	if s.mine(course)["joined_group_at"] == nil {
		t.Fatal("buyer page must show joined")
	}
}
