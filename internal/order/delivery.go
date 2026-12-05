package order

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// Delivery (QT-08 steps 25-29): "Sản phẩm của tôi", time-limited download links, free updates in the same major
// (GD-06), student codes for courses (BR-08).

var (
	ErrNotOwned       = httpx.New(http.StatusForbidden, "NOT_OWNED", "Bạn chưa sở hữu sản phẩm này.")
	ErrNoFile         = httpx.New(http.StatusConflict, "NOT_DOWNLOADABLE", "Sản phẩm này không có file tải (khóa học học qua nhóm kín).")
	ErrStudentMissing = httpx.New(http.StatusNotFound, "STUDENT_NOT_FOUND", "Không tìm thấy mã học viên.")
	ErrStudentJoined  = httpx.New(http.StatusConflict, "STUDENT_ALREADY_JOINED", "Học viên này đã được đánh dấu vào nhóm.")
)

// DownloadStore signs links into the private products bucket (storage.Client.ForBucket(S3_BUCKET_PRODUCTS)).
type DownloadStore interface {
	PresignDownload(ctx context.Context, key, fileName string, ttl time.Duration) (string, error)
}

func major(semver string) int {
	m, _ := strconv.Atoi(strings.SplitN(semver, ".", 2)[0])
	return m
}

// newer compares x.y.z numerically.
func newer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3 && i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

type Owned struct {
	Slug             string    `json:"slug"`
	Name             string    `json:"name"`
	Type             string    `json:"type"`
	OrderCode        string    `json:"order_code"`
	GrantedAt        time.Time `json:"granted_at"`
	PurchasedVersion *string   `json:"purchased_version"`
	// Files: the newest version this purchase covers (same major), the last one downloaded, and whether a free
	// update is waiting. NewMajor = a newer major exists; it is a new purchase, not a free update.
	DownloadVersion *string `json:"download_version"`
	LastDownloaded  *string `json:"last_downloaded"`
	HasUpdate       bool    `json:"has_update"`
	NewMajor        *string `json:"new_major"`
	// Courses.
	StudentCode *string    `json:"student_code"`
	JoinedAt    *time.Time `json:"joined_group_at"`
	GroupLink   string     `json:"group_link,omitempty"`
	LessonCount int        `json:"lesson_count"`
}

// Owned lists active entitlements with what can be downloaded.
func (s *Service) Owned(ctx context.Context, customerID uuid.UUID) ([]Owned, error) {
	rows, err := s.DB.Query(ctx, `SELECT p.id, p.slug, p.name, p.type, o.code, e.granted_at, e.purchased_version, e.major_version, p.group_link,
		(SELECT d.semver FROM downloads d WHERE d.customer_id = e.customer_id AND d.product_id = p.id ORDER BY d.created_at DESC LIMIT 1),
		sc.code, sc.joined_group_at, (SELECT count(*) FROM course_lessons l WHERE l.product_id = p.id)
		FROM entitlements e JOIN products p ON p.id = e.product_id JOIN orders o ON o.id = e.order_id
		LEFT JOIN student_codes sc ON sc.order_id = e.order_id
		WHERE e.customer_id = $1 AND e.revoked_at IS NULL ORDER BY e.granted_at DESC`, customerID)
	if err != nil {
		return nil, err
	}
	type row struct {
		Owned
		productID uuid.UUID
		major     *int
	}
	var list []row
	for rows.Next() {
		var r row
		var group string
		if err := rows.Scan(&r.productID, &r.Slug, &r.Name, &r.Type, &r.OrderCode, &r.GrantedAt, &r.PurchasedVersion, &r.major, &group,
			&r.LastDownloaded, &r.StudentCode, &r.JoinedAt, &r.LessonCount); err != nil {
			rows.Close()
			return nil, err
		}
		if r.Type == "course" {
			r.GroupLink = group // only buyers ever see it
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Owned, 0, len(list))
	for _, r := range list {
		if r.Type != "course" {
			versions, err := s.readyVersions(ctx, r.productID)
			if err != nil {
				return nil, err
			}
			for _, v := range versions {
				if r.major == nil || major(v.semver) == *r.major {
					sv := v.semver
					r.DownloadVersion = &sv
					break
				}
			}
			if len(versions) > 0 && r.major != nil && major(versions[0].semver) > *r.major {
				nm := versions[0].semver
				r.NewMajor = &nm
			}
			base := r.LastDownloaded
			if base == nil {
				base = r.PurchasedVersion
			}
			r.HasUpdate = r.DownloadVersion != nil && base != nil && newer(*r.DownloadVersion, *base)
		}
		out = append(out, r.Owned)
	}
	return out, nil
}

type readyVersion struct {
	id     uuid.UUID
	semver string
}

// readyVersions: newest first.
func (s *Service) readyVersions(ctx context.Context, productID uuid.UUID) ([]readyVersion, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, semver FROM product_versions WHERE product_id = $1 AND status = 'ready'
		ORDER BY string_to_array(semver, '.')::int[] DESC`, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []readyVersion
	for rows.Next() {
		var v readyVersion
		if err := rows.Scan(&v.id, &v.semver); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type Download struct {
	URL       string    `json:"url"`
	FileName  string    `json:"file_name"`
	Version   string    `json:"version"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Download hands out a fresh link (E10: an expired link is simply asked again). Not owned → 403 (E1); a product
// taken off sale still downloads for its buyers (BR-11).
func (s *Service) Download(ctx context.Context, customerID uuid.UUID, slug, ip string) (*Download, error) {
	var productID uuid.UUID
	var typ string
	var maj *int
	err := s.DB.QueryRow(ctx, `SELECT p.id, p.type, e.major_version FROM entitlements e JOIN products p ON p.id = e.product_id
		WHERE e.customer_id = $1 AND p.slug = $2 AND e.revoked_at IS NULL`, customerID, slug).Scan(&productID, &typ, &maj)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotOwned
	}
	if err != nil {
		return nil, err
	}
	if typ == "course" {
		return nil, ErrNoFile
	}
	versions, err := s.readyVersions(ctx, productID)
	if err != nil {
		return nil, err
	}
	var pick *readyVersion
	for i, v := range versions {
		if maj == nil || major(v.semver) == *maj {
			pick = &versions[i]
			break
		}
	}
	if pick == nil {
		return nil, ErrNoFile
	}
	if s.Files == nil {
		return nil, httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho file đang lỗi, thử lại sau.")
	}
	name := slug + "-v" + pick.semver + ".zip"
	ttl := s.DownloadTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	url, err := s.Files.PresignDownload(ctx, slug+"/"+name, name, ttl)
	if err != nil {
		return nil, httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho file đang lỗi, thử lại sau.")
	}
	exp := time.Now().Add(ttl)
	var ipp *string
	if ip != "" {
		ipp = &ip
	}
	if _, err := s.DB.Exec(ctx, `INSERT INTO downloads (customer_id, product_id, version_id, semver, ip, expires_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		customerID, productID, pick.id, pick.semver, ipp, exp); err != nil {
		return nil, err
	}
	return &Download{URL: url, FileName: name, Version: pick.semver, ExpiresAt: exp}, nil
}

type Student struct {
	Code      string     `json:"code"`
	Email     string     `json:"email"`
	Name      string     `json:"name"`
	Course    string     `json:"course"`
	OrderCode string     `json:"order_code"`
	Revoked   bool       `json:"revoked"`
	JoinedAt  *time.Time `json:"joined_group_at"`
	JoinedBy  *string    `json:"joined_by"`
	CreatedAt time.Time  `json:"created_at"`
}

const studentSelect = `SELECT sc.code, c.email, c.name, p.name, o.code, (o.status = 'refunded'), sc.joined_group_at, u.email, sc.created_at
	FROM student_codes sc JOIN customers c ON c.id = sc.customer_id JOIN products p ON p.id = sc.product_id JOIN orders o ON o.id = sc.order_id
	LEFT JOIN users u ON u.id = sc.joined_by`

// Students is the CEO's list to match a code when someone asks to join the group (step 29). q = code or email part.
func (s *Service) Students(ctx context.Context, q, filter string) ([]Student, error) {
	where, args := []string{}, []any{}
	if q = strings.TrimSpace(q); q != "" {
		args = append(args, "%"+strings.ToLower(q)+"%")
		where = append(where, "(lower(sc.code) LIKE $1 OR lower(c.email) LIKE $1)")
	}
	switch filter {
	case "waiting":
		where = append(where, "sc.joined_group_at IS NULL AND o.status <> 'refunded'")
	case "joined":
		where = append(where, "sc.joined_group_at IS NOT NULL")
	case "", "all":
	default:
		return nil, ErrBadInput
	}
	sql := studentSelect
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.DB.Query(ctx, sql+" ORDER BY sc.created_at DESC LIMIT 200", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Student])
}

// MarkJoined records that the CEO let the student into the private group (BR-08: only with a valid code).
func (s *Service) MarkJoined(ctx context.Context, code string, a Actor) (*Student, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var orderID string
	var joined *time.Time
	var refunded bool
	err = tx.QueryRow(ctx, `SELECT sc.order_id::text, sc.joined_group_at, o.status = 'refunded' FROM student_codes sc JOIN orders o ON o.id = sc.order_id
		WHERE sc.code = $1 FOR UPDATE OF sc`, code).Scan(&orderID, &joined, &refunded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrStudentMissing
	}
	if err != nil {
		return nil, err
	}
	if joined != nil {
		return nil, ErrStudentJoined
	}
	if refunded {
		return nil, ErrState
	}
	if _, err := tx.Exec(ctx, `UPDATE student_codes SET joined_group_at = NOW(), joined_by = $2 WHERE code = $1`, code, a.UserID); err != nil {
		return nil, err
	}
	if err := logEvent(ctx, tx, &orderID, nil, a, "ceo_student_joined", "Duyệt "+code+" vào nhóm kín"); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, studentSelect+" WHERE sc.code = $1", code)
	if err != nil {
		return nil, err
	}
	st, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Student])
	return &st, err
}
