package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/storage"
)

// Store is the private products bucket (storage.Client.ForBucket(S3_BUCKET_PRODUCTS)).
type Store interface {
	PresignPut(ctx context.Context, key string, size int64, contentType string) (string, error)
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Delete(ctx context.Context, key string) error
}

type Service struct {
	DB    *pgxpool.Pool
	Store Store
}

// latest = newest ready version by semver; lesson_count for courses.
const productCols = `p.id::text, p.slug, p.name, p.type, p.price_vnd, p.supported_software, p.description, p.group_link, p.status, p.created_at, p.updated_at,
	(SELECT v.semver FROM product_versions v WHERE v.product_id = p.id AND v.status = 'ready'
	 ORDER BY string_to_array(v.semver, '.')::int[] DESC LIMIT 1),
	(SELECT count(*) FROM course_lessons l WHERE l.product_id = p.id)`

func scanProduct(row pgx.Row) (*Product, error) {
	p := &Product{}
	err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.Type, &p.PriceVND, &p.SupportedSoftware, &p.Description, &p.GroupLink, &p.Status,
		&p.CreatedAt, &p.UpdatedAt, &p.LatestVersion, &p.LessonCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.label()
	return p, nil
}

func (s *Service) list(ctx context.Context, where string, args ...any) ([]Product, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+productCols+` FROM products p `+where+` ORDER BY p.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Product{}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// List is the admin list: every product, whatever its status (BR-11: Ngừng bán stays here).
func (s *Service) List(ctx context.Context) ([]Product, error) { return s.list(ctx, "") }

// Public lists only products on sale (D6-03).
func (s *Service) Public(ctx context.Context) ([]Product, error) {
	return s.list(ctx, "WHERE p.status = 'active'")
}

func (s *Service) PublicBySlug(ctx context.Context, slug string) (*Product, []Lesson, error) {
	p, err := scanProduct(s.DB.QueryRow(ctx, `SELECT `+productCols+` FROM products p WHERE p.slug = $1 AND p.status = 'active'`, slug))
	if err != nil {
		return nil, nil, err
	}
	ls, err := s.lessons(ctx, p.ID)
	return p, ls, err
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Product, error) {
	return scanProduct(s.DB.QueryRow(ctx, `SELECT `+productCols+` FROM products p WHERE p.id = $1`, id))
}

type Detail struct {
	Product  *Product  `json:"product"`
	Versions []Version `json:"versions"`
	Lessons  []Lesson  `json:"lessons"`
}

func (s *Service) Detail(ctx context.Context, id uuid.UUID) (*Detail, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT id::text, semver, s3_key, size_bytes, sha256, tested_on, notes, status, error, created_at, uploaded_at
		FROM product_versions WHERE product_id = $1 ORDER BY string_to_array(semver, '.')::int[] DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := &Detail{Product: p, Versions: []Version{}}
	for rows.Next() {
		var v Version
		var key string
		if err := rows.Scan(&v.ID, &v.Semver, &key, &v.SizeBytes, &v.SHA256, &v.TestedOn, &v.Notes, &v.Status, &v.Error, &v.CreatedAt, &v.UploadedAt); err != nil {
			return nil, err
		}
		v.FileName = ZipName(p.Slug, v.Semver)
		d.Versions = append(d.Versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	d.Lessons, err = s.lessons(ctx, p.ID)
	return d, err
}

func (s *Service) lessons(ctx context.Context, productID string) ([]Lesson, error) {
	rows, err := s.DB.Query(ctx, `SELECT position, title, video_url, duration_minutes FROM course_lessons WHERE product_id = $1 ORDER BY position`, productID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Lesson])
}

func (s *Service) Create(ctx context.Context, in ProductInput) (*Product, error) {
	if bad := in.Validate(true); len(bad) > 0 {
		return nil, invalid("INVALID_PRODUCT", bad)
	}
	var id uuid.UUID
	err := s.DB.QueryRow(ctx, `INSERT INTO products (slug, name, type, price_vnd, supported_software, description, group_link)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, in.Slug, in.Name, in.Type, in.PriceVND, in.SupportedSoftware, in.Description, in.GroupLink).Scan(&id)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return nil, ErrSlugTaken
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Update changes what buyers see (name, price, software, description, group link); slug and type are fixed.
func (s *Service) Update(ctx context.Context, id uuid.UUID, in ProductInput) (*Product, error) {
	if bad := in.Validate(false); len(bad) > 0 {
		return nil, invalid("INVALID_PRODUCT", bad)
	}
	tag, err := s.DB.Exec(ctx, `UPDATE products SET name=$2, price_vnd=$3, supported_software=$4, description=$5, group_link=$6, updated_at=NOW() WHERE id=$1`,
		id, in.Name, in.PriceVND, in.SupportedSoftware, in.Description, in.GroupLink)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return s.Get(ctx, id)
}

// SetStatus is Đang bán / Ngừng bán. Opening a sale needs something to deliver: a ready version, or lessons for a course.
func (s *Service) SetStatus(ctx context.Context, id uuid.UUID, status string) (*Product, error) {
	if status != "active" && status != "inactive" {
		return nil, invalid("INVALID_STATUS", []string{"trạng thái (active hoặc inactive)"})
	}
	p, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if status == "active" {
		ok := p.LatestVersion != nil
		if p.Type == "course" {
			ok = p.LessonCount > 0
		}
		if !ok {
			return nil, ErrNotReady
		}
	}
	if _, err := s.DB.Exec(ctx, `UPDATE products SET status = $2, updated_at = NOW() WHERE id = $1`, id, status); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

type UploadTicket struct {
	Version     Version `json:"version"`
	UploadURL   string  `json:"upload_url"`
	ContentType string  `json:"content_type"`
}

// RequestUpload records a pending version and returns a presigned PUT for exactly the declared size.
// Re-requesting a version that is not ready yet (pending or failed) replaces its declaration.
func (s *Service) RequestUpload(ctx context.Context, id uuid.UUID, in UploadInput) (*UploadTicket, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if bad := in.Validate(p.Slug, p.Type); len(bad) > 0 {
		return nil, invalid("INVALID_VERSION", bad)
	}
	key := ObjectKey(p.Slug, in.Semver)
	var vid string
	err = s.DB.QueryRow(ctx, `INSERT INTO product_versions (product_id, semver, s3_key, size_bytes, sha256, tested_on, notes) VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (product_id, semver) DO UPDATE SET size_bytes = EXCLUDED.size_bytes, sha256 = EXCLUDED.sha256, tested_on = EXCLUDED.tested_on,
		notes = EXCLUDED.notes, status = 'pending', error = NULL, uploaded_at = NULL, created_at = NOW()
		WHERE product_versions.status <> 'ready' RETURNING id::text`, id, in.Semver, key, in.SizeBytes, in.SHA256, in.TestedOn, in.Notes).Scan(&vid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrVersionExists
	}
	if err != nil {
		return nil, err
	}
	u, err := s.Store.PresignPut(ctx, key, in.SizeBytes, ZipContentType)
	if err != nil {
		return nil, ErrStore
	}
	v, err := s.version(ctx, id, vid, p.Slug)
	if err != nil {
		return nil, err
	}
	return &UploadTicket{Version: *v, UploadURL: u, ContentType: ZipContentType}, nil
}

func (s *Service) version(ctx context.Context, productID uuid.UUID, vid, slug string) (*Version, error) {
	v := &Version{}
	err := s.DB.QueryRow(ctx, `SELECT id::text, semver, size_bytes, sha256, tested_on, notes, status, error, created_at, uploaded_at
		FROM product_versions WHERE id = $1 AND product_id = $2`, vid, productID).
		Scan(&v.ID, &v.Semver, &v.SizeBytes, &v.SHA256, &v.TestedOn, &v.Notes, &v.Status, &v.Error, &v.CreatedAt, &v.UploadedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	v.FileName = ZipName(slug, v.Semver)
	return v, nil
}

// CompleteUpload reads the file back from the bucket and checks size and sha256 (D6-01). A mismatch deletes the object.
func (s *Service) CompleteUpload(ctx context.Context, id uuid.UUID, vid uuid.UUID) (*Version, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	v, err := s.version(ctx, id, vid.String(), p.Slug)
	if err != nil {
		return nil, err
	}
	if v.Status != "pending" {
		return nil, ErrNotPending
	}
	key := ObjectKey(p.Slug, v.Semver)
	body, _, err := s.Store.Open(ctx, key)
	if errors.Is(err, storage.ErrNoObject) {
		return nil, ErrUploadMissing
	}
	if err != nil {
		return nil, ErrStore
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(body, MaxZipBytes+1))
	body.Close()
	if err != nil {
		return nil, ErrStore
	}
	got := hex.EncodeToString(h.Sum(nil))
	if n != v.SizeBytes || got != v.SHA256 {
		_ = s.Store.Delete(ctx, key)
		msg := fmt.Sprintf("sha256 %s, %d byte; khai báo %s, %d byte", got, n, v.SHA256, v.SizeBytes)
		if _, err := s.DB.Exec(ctx, `UPDATE product_versions SET status = 'failed', error = $2 WHERE id = $1`, vid, msg); err != nil {
			return nil, err
		}
		return nil, ErrShaMismatch
	}
	if _, err := s.DB.Exec(ctx, `UPDATE product_versions SET status = 'ready', error = NULL, uploaded_at = NOW() WHERE id = $1`, vid); err != nil {
		return nil, err
	}
	if _, err := s.DB.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1`, id); err != nil {
		return nil, err
	}
	return s.version(ctx, id, vid.String(), p.Slug)
}

// SetLessons replaces the course's lesson list in the given order.
func (s *Service) SetLessons(ctx context.Context, id uuid.UUID, items []Lesson) ([]Lesson, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.Type != "course" {
		return nil, ErrNotCourse
	}
	if len(items) > maxLessons {
		return nil, invalid("INVALID_LESSONS", []string{fmt.Sprintf("tối đa %d bài", maxLessons)})
	}
	for i := range items {
		if !items[i].validate() {
			return nil, invalid("INVALID_LESSONS", []string{fmt.Sprintf("bài %d (tiêu đề, link video http/https, thời lượng 0-600 phút)", i+1)})
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM course_lessons WHERE product_id = $1`, id); err != nil {
		return nil, err
	}
	for i, l := range items {
		if _, err := tx.Exec(ctx, `INSERT INTO course_lessons (product_id, position, title, video_url, duration_minutes) VALUES ($1,$2,$3,$4,$5)`,
			id, i+1, l.Title, l.VideoURL, l.DurationMinutes); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE products SET updated_at = NOW() WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.lessons(ctx, p.ID)
}
