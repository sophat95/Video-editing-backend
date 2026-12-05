// Package catalog is the digital product catalog (QT-08, mảng 2): products, versioned .zip files in the private
// products bucket (uploaded by the browser through a presigned PUT, then checked by sha256), course lessons, and
// the Đang bán / Ngừng bán switch. AI never publishes here: every write comes from the CEO (BR-03).
package catalog

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

const (
	MaxZipBytes    = 2 << 30 // 2 GiB per packaged version
	maxLessons     = 200
	ZipContentType = "application/zip"
)

var (
	slugRe   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	semverRe = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
	shaRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)

	Types        = map[string]string{"plugin": "Plugin / script AE, Pr", "skill": "Skill AI", "template": "Template / preset / LUT", "course": "Khóa học"}
	StatusLabels = map[string]string{"draft": "Nháp", "active": "Đang bán", "inactive": "Ngừng bán"}
)

var (
	ErrNotFound        = httpx.New(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Không tìm thấy sản phẩm.")
	ErrVersionNotFound = httpx.New(http.StatusNotFound, "VERSION_NOT_FOUND", "Không tìm thấy phiên bản.")
	ErrSlugTaken       = httpx.New(http.StatusConflict, "SLUG_TAKEN", "Mã sản phẩm đã có. Mỗi sản phẩm một mã riêng.")
	ErrVersionExists   = httpx.New(http.StatusConflict, "VERSION_EXISTS", "Phiên bản này đã upload xong. Tăng số phiên bản để ra bản mới.")
	ErrNotReady        = httpx.New(http.StatusConflict, "PRODUCT_NOT_READY", "Chưa mở bán được: cần ít nhất một phiên bản đã upload xong (khóa học: ít nhất một bài học).")
	ErrNotCourse       = httpx.New(http.StatusConflict, "NOT_A_COURSE", "Chỉ khóa học mới có danh sách bài học.")
	ErrUploadMissing   = httpx.New(http.StatusConflict, "UPLOAD_MISSING", "Chưa thấy file trên kho. Upload file rồi bấm xác nhận lại.")
	ErrShaMismatch     = httpx.New(http.StatusConflict, "SHA256_MISMATCH", "File trên kho không khớp sha256 (hoặc kích thước) đã khai báo. File đã bị xoá, sếp upload lại.")
	ErrNotPending      = httpx.New(http.StatusConflict, "VERSION_NOT_PENDING", "Phiên bản này không chờ upload.")
	ErrStore           = httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho file đang lỗi, sếp thử lại sau.")
)

func invalid(code string, fields []string) *httpx.Error {
	return httpx.New(http.StatusBadRequest, code, "Thiếu hoặc sai: "+strings.Join(fields, ", ")+".")
}

type Product struct {
	ID                string    `json:"id"`
	Slug              string    `json:"slug"`
	Name              string    `json:"name"`
	Type              string    `json:"type"`
	TypeLabel         string    `json:"type_label"`
	PriceVND          int64     `json:"price_vnd"`
	SupportedSoftware string    `json:"supported_software"`
	Description       string    `json:"description"`
	GroupLink         string    `json:"group_link"`
	Status            string    `json:"status"`
	StatusLabel       string    `json:"status_label"`
	LatestVersion     *string   `json:"latest_version"`
	LessonCount       int       `json:"lesson_count"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (p *Product) label() {
	p.TypeLabel, p.StatusLabel = Types[p.Type], StatusLabels[p.Status]
}

type Version struct {
	ID         string     `json:"id"`
	Semver     string     `json:"semver"`
	FileName   string     `json:"file_name"`
	SizeBytes  int64      `json:"size_bytes"`
	SHA256     string     `json:"sha256"`
	TestedOn   string     `json:"tested_on"`
	Notes      string     `json:"notes"`
	Status     string     `json:"status"`
	Error      *string    `json:"error"`
	CreatedAt  time.Time  `json:"created_at"`
	UploadedAt *time.Time `json:"uploaded_at"`
}

type Lesson struct {
	Position        int    `json:"position"`
	Title           string `json:"title"`
	VideoURL        string `json:"video_url"`
	DurationMinutes int    `json:"duration_minutes"`
}

// ProductInput is what the CEO types. Slug and type are fixed after creation (file keys and buyers depend on them).
type ProductInput struct {
	Slug              string `json:"slug"`
	Name              string `json:"name"`
	Type              string `json:"type"`
	PriceVND          int64  `json:"price_vnd"`
	SupportedSoftware string `json:"supported_software"`
	Description       string `json:"description"`
	GroupLink         string `json:"group_link"`
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func hasNUL(ss ...string) bool {
	for _, s := range ss {
		if strings.ContainsRune(s, 0) {
			return true
		}
	}
	return false
}

// Validate trims the input and lists what is wrong. create=false skips slug and type (they cannot change).
func (in *ProductInput) Validate(create bool) []string {
	in.Slug, in.Name = strings.TrimSpace(in.Slug), strings.TrimSpace(in.Name)
	in.SupportedSoftware, in.Description, in.GroupLink = strings.TrimSpace(in.SupportedSoftware), strings.TrimSpace(in.Description), strings.TrimSpace(in.GroupLink)
	var bad []string
	if create {
		if len(in.Slug) < 3 || len(in.Slug) > 60 || !slugRe.MatchString(in.Slug) {
			bad = append(bad, "mã sản phẩm (kebab-case: chữ thường, số, gạch nối; 3-60 ký tự)")
		}
		if Types[in.Type] == "" {
			bad = append(bad, "loại sản phẩm")
		}
	}
	if in.Name == "" || len([]rune(in.Name)) > 120 {
		bad = append(bad, "tên sản phẩm")
	}
	if in.PriceVND <= 0 || in.PriceVND > 100_000_000 {
		bad = append(bad, "giá (VNĐ, lớn hơn 0)")
	}
	if len([]rune(in.SupportedSoftware)) > 200 || len([]rune(in.Description)) > 5000 {
		bad = append(bad, "mô tả quá dài")
	}
	if in.GroupLink != "" && (!httpURL(in.GroupLink) || len(in.GroupLink) > 500) {
		bad = append(bad, "link nhóm kín (http/https)")
	}
	if hasNUL(in.Slug, in.Name, in.SupportedSoftware, in.Description, in.GroupLink) {
		bad = append(bad, "ký tự không hợp lệ")
	}
	return bad
}

type UploadInput struct {
	Semver    string `json:"semver"`
	FileName  string `json:"file_name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	TestedOn  string `json:"tested_on"`
	Notes     string `json:"notes"`
}

// ZipName is the only accepted file name for a version (QT-08 step 14): <slug>-v<semver>.zip.
func ZipName(slug, semver string) string { return fmt.Sprintf("%s-v%s.zip", slug, semver) }

// ObjectKey places the file in the products bucket under its product.
func ObjectKey(slug, semver string) string { return slug + "/" + ZipName(slug, semver) }

func (in *UploadInput) Validate(slug, typ string) []string {
	in.Semver, in.FileName = strings.TrimSpace(in.Semver), strings.TrimSpace(in.FileName)
	in.SHA256, in.TestedOn, in.Notes = strings.ToLower(strings.TrimSpace(in.SHA256)), strings.TrimSpace(in.TestedOn), strings.TrimSpace(in.Notes)
	var bad []string
	if !semverRe.MatchString(in.Semver) {
		bad = append(bad, "số phiên bản (dạng 1.0.0)")
	} else if in.FileName != ZipName(slug, in.Semver) {
		bad = append(bad, fmt.Sprintf("tên file (phải là %s)", ZipName(slug, in.Semver)))
	}
	if in.SizeBytes <= 0 || in.SizeBytes > MaxZipBytes {
		bad = append(bad, "kích thước file (tối đa 2 GB)")
	}
	if !shaRe.MatchString(in.SHA256) {
		bad = append(bad, "sha256 (64 ký tự hex)")
	}
	if typ == "plugin" && in.TestedOn == "" { // BR-09: a plugin states the AE / Pr version it was tested on
		bad = append(bad, "phiên bản AE / Pr đã thử")
	}
	if len([]rune(in.TestedOn)) > 200 || len([]rune(in.Notes)) > 2000 || hasNUL(in.TestedOn, in.Notes) {
		bad = append(bad, "ghi chú quá dài")
	}
	return bad
}

func (l *Lesson) validate() bool {
	l.Title, l.VideoURL = strings.TrimSpace(l.Title), strings.TrimSpace(l.VideoURL)
	return l.Title != "" && len([]rune(l.Title)) <= 200 && httpURL(l.VideoURL) && len(l.VideoURL) <= 500 &&
		l.DurationMinutes >= 0 && l.DurationMinutes <= 600 && !hasNUL(l.Title, l.VideoURL)
}
