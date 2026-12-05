//go:build integration

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// Wave 6 acceptance (build-plan D6-01..03, QT-08 §10, BR-09, BR-11) against the real router and PostgreSQL.

func (w *ceo) products() *memStore { return w.d.Products.(*memStore) }

func (w *ceo) newProduct(slug, typ string, price int) string {
	w.t.Helper()
	r := w.do(w.c, "POST", "/api/v1/admin/products", w.token, map[string]any{"slug": slug, "name": "Glow Text Pack", "type": typ, "price_vnd": price,
		"supported_software": "After Effects 2024+", "description": "12 hiệu ứng chữ phát sáng.", "group_link": ""})
	if r.Status != 201 {
		w.t.Fatalf("create %s: %d %v", slug, r.Status, r.Body)
	}
	return r.Body["id"].(string)
}

// upload declares a version, puts the bytes where the presigned URL points, then asks the server to verify.
func (w *ceo) upload(id, slug, semver string, body []byte, declared string) resp {
	w.t.Helper()
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	if declared != "" {
		sha = declared
	}
	t := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/versions", w.token, map[string]any{"semver": semver, "file_name": slug + "-v" + semver + ".zip",
		"size_bytes": len(body), "sha256": sha, "tested_on": "AE 2024 (24.6)", "notes": "Bản đầu"})
	if t.Status != 201 {
		w.t.Fatalf("request upload: %d %v", t.Status, t.Body)
	}
	u := t.Body["upload_url"].(string)
	key := strings.SplitN(strings.TrimPrefix(u, "http://minio.test/products/"), "?", 2)[0]
	w.products().put(key, body)
	vid := t.Body["version"].(map[string]any)["id"].(string)
	return w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/versions/"+vid+"/complete", w.token, nil)
}

func publicSlugs(w *ceo) string {
	r := w.do(w.client(), "GET", "/api/v1/public/products", "", nil)
	if r.Status != 200 {
		w.t.Fatalf("public list: %d %v", r.Status, r.Body)
	}
	var b strings.Builder
	for _, it := range r.Body["items"].([]any) {
		b.WriteString(it.(map[string]any)["slug"].(string) + " ")
	}
	return b.String()
}

// D6-01: plugin glow-text-pack at 390.000đ; the .zip lands in the private bucket and its sha256 matches.
func TestD6_01_UploadVerifiedBySHA256(t *testing.T) {
	w := newCEO(t)
	slug := "glow-text-pack-" + strings.ToLower(uniq("x")[2:])
	id := w.newProduct(slug, "plugin", 390000)
	zip := []byte("PK\x03\x04 glow text pack v1.0.0 " + slug)

	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/versions", w.token, map[string]any{"semver": "1.0.0", "file_name": "glow.zip",
		"size_bytes": 10, "sha256": strings.Repeat("a", 64)}); r.Status != 400 || errCode(r) != "INVALID_VERSION" {
		t.Fatalf("wrong file name / no tested_on: %d %v", r.Status, r.Body)
	}
	// Wrong bytes: the server reads the object back, refuses it and deletes it.
	bad := w.upload(id, slug, "1.0.0", zip, strings.Repeat("0", 64))
	if bad.Status != 409 || errCode(bad) != "SHA256_MISMATCH" {
		t.Fatalf("mismatch: %d %v", bad.Status, bad.Body)
	}
	if _, ok := w.products().get(slug + "/" + slug + "-v1.0.0.zip"); ok {
		t.Fatal("a file that failed the sha256 check must be deleted")
	}
	ok := w.upload(id, slug, "1.0.0", zip, "")
	if ok.Status != 200 || ok.Body["status"] != "ready" || ok.Body["file_name"] != slug+"-v1.0.0.zip" {
		t.Fatalf("verified upload: %d %v", ok.Status, ok.Body)
	}
	if got, _ := w.products().get(slug + "/" + slug + "-v1.0.0.zip"); got != string(zip) {
		t.Fatal("file not in the products bucket")
	}
	d := w.do(w.c, "GET", "/api/v1/admin/products/"+id, w.token, nil).Body
	p := d["product"].(map[string]any)
	if p["price_vnd"] != float64(390000) || p["type_label"] != "Plugin / script AE, Pr" || p["latest_version"] != "1.0.0" || p["status"] != "draft" {
		t.Fatalf("product: %v", p)
	}
	if v := d["versions"].([]any)[0].(map[string]any); v["tested_on"] != "AE 2024 (24.6)" || v["uploaded_at"] == nil {
		t.Fatalf("version: %v", v)
	}
	again := map[string]any{"semver": "1.0.0", "file_name": slug + "-v1.0.0.zip", "size_bytes": len(zip), "sha256": strings.Repeat("b", 64), "tested_on": "AE 2025"}
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/versions", w.token, again); r.Status != 409 || errCode(r) != "VERSION_EXISTS" {
		t.Fatalf("re-upload of a ready version: %d %v", r.Status, r.Body)
	}
}

// D6-02: a duplicate slug or a slug that is not kebab-case is refused.
func TestD6_02_SlugRules(t *testing.T) {
	w := newCEO(t)
	slug := "lut-night-" + strings.ToLower(uniq("x")[2:])
	w.newProduct(slug, "template", 190000)
	if r := w.do(w.c, "POST", "/api/v1/admin/products", w.token, map[string]any{"slug": slug, "name": "Khác", "type": "template", "price_vnd": 1}); r.Status != 409 || errCode(r) != "SLUG_TAKEN" {
		t.Fatalf("duplicate slug: %d %v", r.Status, r.Body)
	}
	for _, s := range []string{"Night_LUT", "night lut", "night--lut", "đêm"} {
		if r := w.do(w.c, "POST", "/api/v1/admin/products", w.token, map[string]any{"slug": s, "name": "x", "type": "template", "price_vnd": 1}); r.Status != 400 || errCode(r) != "INVALID_PRODUCT" {
			t.Fatalf("slug %q: %d %v", s, r.Status, r.Body)
		}
	}
}

// D6-03 / BR-11: Ngừng bán removes the product from the public list but keeps it in admin.
func TestD6_03_InactiveHiddenFromPublic(t *testing.T) {
	w := newCEO(t)
	slug := "caption-sync-" + strings.ToLower(uniq("x")[2:])
	id := w.newProduct(slug, "skill", 250000)
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/status", w.token, map[string]any{"status": "active"}); r.Status != 409 || errCode(r) != "PRODUCT_NOT_READY" {
		t.Fatalf("open sale without a file: %d %v", r.Status, r.Body)
	}
	if strings.Contains(publicSlugs(w), slug) {
		t.Fatal("a draft product is public")
	}
	if r := w.upload(id, slug, "1.0.0", []byte("PK skill"), ""); r.Status != 200 {
		t.Fatalf("upload: %d %v", r.Status, r.Body)
	}
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/status", w.token, map[string]any{"status": "active"}); r.Status != 200 || r.Body["status_label"] != "Đang bán" {
		t.Fatalf("open sale: %d %v", r.Status, r.Body)
	}
	if !strings.Contains(publicSlugs(w), slug) {
		t.Fatal("active product missing from the public list")
	}
	pub := w.do(w.client(), "GET", "/api/v1/public/products/"+slug, "", nil)
	if pub.Status != 200 || pub.Body["product"].(map[string]any)["latest_version"] != "1.0.0" {
		t.Fatalf("public product: %d %v", pub.Status, pub.Body)
	}
	if strings.Contains(strings.ToLower(strings.Join(keys(pub.Body["product"].(map[string]any)), ",")), "group") {
		t.Fatal("public product must not expose the group link")
	}
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/status", w.token, map[string]any{"status": "inactive"}); r.Status != 200 || r.Body["status_label"] != "Ngừng bán" {
		t.Fatalf("stop sale: %d %v", r.Status, r.Body)
	}
	if strings.Contains(publicSlugs(w), slug) {
		t.Fatal("D6-03: inactive product still public")
	}
	if r := w.do(w.client(), "GET", "/api/v1/public/products/"+slug, "", nil); r.Status != 404 {
		t.Fatalf("inactive product page: %d", r.Status)
	}
	found := false
	for _, it := range w.do(w.c, "GET", "/api/v1/admin/products", w.token, nil).Body["items"].([]any) {
		found = found || it.(map[string]any)["slug"] == slug
	}
	if !found {
		t.Fatal("D6-03: inactive product must stay in admin")
	}
}

// Courses: lessons with video links, opened for sale with lessons only; links never shown publicly.
func TestCourseLessons(t *testing.T) {
	w := newCEO(t)
	slug := "blender-re-" + strings.ToLower(uniq("x")[2:])
	id := w.newProduct(slug, "course", 1290000)
	if r := w.do(w.c, "PUT", "/api/v1/admin/products/"+id+"/lessons", w.token, map[string]any{"items": []map[string]any{{"title": "Bài 1", "video_url": "ftp://x"}}}); r.Status != 400 {
		t.Fatalf("bad video link: %d %v", r.Status, r.Body)
	}
	items := []map[string]any{{"title": "Dựng cảnh từ mặt bằng", "video_url": "https://youtu.be/abc", "duration_minutes": 18},
		{"title": "Camera bay", "video_url": "https://youtu.be/def", "duration_minutes": 22}}
	if r := w.do(w.c, "PUT", "/api/v1/admin/products/"+id+"/lessons", w.token, map[string]any{"items": items}); r.Status != 200 || len(r.Body["items"].([]any)) != 2 {
		t.Fatalf("set lessons: %d %v", r.Status, r.Body)
	}
	if r := w.do(w.c, "POST", "/api/v1/admin/products/"+id+"/status", w.token, map[string]any{"status": "active"}); r.Status != 200 {
		t.Fatalf("course with lessons opens: %d %v", r.Status, r.Body)
	}
	pub := w.do(w.client(), "GET", "/api/v1/public/products/"+slug, "", nil)
	ls := pub.Body["lessons"].([]any)
	if len(ls) != 2 || ls[0].(map[string]any)["video_url"] != nil || pub.Body["product"].(map[string]any)["lesson_count"] != float64(2) {
		t.Fatalf("public lessons: %v", pub.Body)
	}
	plugin := w.newProduct("plug-"+strings.ToLower(uniq("x")[2:]), "plugin", 1)
	if r := w.do(w.c, "PUT", "/api/v1/admin/products/"+plugin+"/lessons", w.token, map[string]any{"items": items}); r.Status != 409 || errCode(r) != "NOT_A_COURSE" {
		t.Fatalf("lessons on a plugin: %d %v", r.Status, r.Body)
	}
	if r := w.do(w.client(), "GET", "/api/v1/admin/products", "", nil); r.Status != 401 {
		t.Fatalf("admin without token: %d", r.Status)
	}
}

func keys(m map[string]any) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}
