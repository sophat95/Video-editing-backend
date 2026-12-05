package studio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"

	"github.com/sophat95/Video-editing-backend/internal/catalog"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
	"github.com/sophat95/Video-editing-backend/internal/skills"
)

var (
	ErrNotFound       = httpx.New(http.StatusNotFound, "STUDIO_NOT_FOUND", "Không tìm thấy báo cáo / sản phẩm.")
	ErrNotOpen        = httpx.New(http.StatusConflict, "GATE_NOT_OPEN", "Gate này chưa trình hoặc đã quyết định.")
	ErrAction         = httpx.New(http.StatusBadRequest, "ACTION_NOT_ALLOWED", "Thao tác không hợp lệ ở Gate này.")
	ErrOption         = httpx.New(http.StatusBadRequest, "OPTION_REQUIRED", "Chọn một phiếu sản phẩm hợp lệ.")
	ErrNote           = httpx.New(http.StatusBadRequest, "NOTE_REQUIRED", "Ghi rõ cần sửa gì.")
	ErrPrice          = httpx.New(http.StatusBadRequest, "INVALID_PRICE", "Giá phải từ 1.000đ đến 100.000.000đ.")
	ErrBusy           = httpx.New(http.StatusConflict, "STUDIO_BUSY", "Đang có một lần đề xuất / đóng gói chưa xong.")
	ErrNotActive      = httpx.New(http.StatusConflict, "PRODUCT_NOT_ACTIVE", "Sản phẩm chưa Đang bán: sếp mở bán trong Cửa hàng rồi mới soạn bài ra mắt.")
	ErrPackage        = httpx.New(http.StatusConflict, "PACKAGE_INVALID", "Gói chưa dùng được (thiếu file, sai sha256 hoặc plugin chưa ghi phiên bản đã chạy thử).")
	ErrStore          = httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho file đang lỗi, thử lại sau.")
	ErrNothingToRetry = httpx.New(http.StatusConflict, "NOTHING_TO_RETRY", "Không có bước nào lỗi để chạy lại.")
)

// Gate actions (QT-08 §4): S1 picks a card; S2-S4 approve or ask for changes; S5 is acknowledged.
var allowed = map[int][]string{1: {"select_option", "request_changes", "cancel"}, 2: {"approve", "request_changes", "cancel"},
	3: {"approve", "request_changes", "cancel"}, 4: {"approve", "request_changes", "cancel"}, 5: {"approve", "request_changes"}}

func Allowed(gate int, action string) bool {
	for _, a := range allowed[gate] {
		if a == action {
			return true
		}
	}
	return false
}

type Item struct {
	ID        uuid.UUID       `json:"id"`
	Slug      string          `json:"slug"`
	Name      string          `json:"name"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	PriceVND  int             `json:"price_vnd"`
	Semver    string          `json:"semver"`
	Source    string          `json:"source_path"`
	Card      json.RawMessage `json:"card"`
	ProductID *uuid.UUID      `json:"product_id"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type Report struct {
	ID         uuid.UUID       `json:"id"`
	ItemID     *uuid.UUID      `json:"item_id"`
	ItemName   *string         `json:"item_name"`
	Gate       int             `json:"gate"`
	Attempt    int             `json:"attempt"`
	Status     string          `json:"status"`
	Payload    json.RawMessage `json:"payload"`
	Error      *string         `json:"error"`
	Decision   *string         `json:"decision"`
	DecidedAt  *time.Time      `json:"decided_at"`
	CreatedAt  time.Time       `json:"created_at"`
	AgentJobID *uuid.UUID      `json:"agent_job_id"`
}

const itemCols = `id, slug, name, type, status, price_vnd, semver, source_path, card, product_id, created_at, updated_at`
const reportCols = `r.id, r.item_id, i.name, r.gate, r.attempt, r.status, r.payload, r.error, r.decision, r.decided_at, r.created_at, r.agent_job_id`
const reportFrom = ` FROM studio_reports r LEFT JOIN studio_items i ON i.id = r.item_id`

// Files: the artifacts bucket (agent uploads) and the products bucket (what buyers download).
type Artifacts interface {
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	PresignGet(ctx context.Context, key string) (string, error)
}
type Products interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
}

type Service struct {
	DB        *pgxpool.Pool
	Artifacts Artifacts
	Products  Products
	Catalog   *catalog.Service
	Mode      string // AGENT_SOURCE: auto simulates S1 without an editing PC
	ShopURL   string
}

type Actor struct {
	UserID uuid.UUID
	IP     string
}

func (s *Service) device(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM agent_devices WHERE revoked_at IS NULL`).Scan(&n)
	return n > 0, err
}

// Overview: every product idea and the open reports (waiting, presented, failed).
func (s *Service) Overview(ctx context.Context) ([]Item, []Report, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+itemCols+` FROM studio_items ORDER BY updated_at DESC LIMIT 200`)
	if err != nil {
		return nil, nil, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	if err != nil {
		return nil, nil, err
	}
	rows, err = s.DB.Query(ctx, `SELECT `+reportCols+reportFrom+` WHERE r.status IN ('waiting','presented','failed') ORDER BY r.created_at DESC LIMIT 100`)
	if err != nil {
		return nil, nil, err
	}
	reps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Report])
	return items, reps, err
}

func (s *Service) Report(ctx context.Context, id uuid.UUID) (*Report, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+reportCols+reportFrom+` WHERE r.id = $1`, id)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Report])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Payload = s.withURLs(ctx, r.Payload)
	return &r, nil
}

// withURLs adds a short-lived link to every section that names a stored file.
func (s *Service) withURLs(ctx context.Context, payload json.RawMessage) json.RawMessage {
	if s.Artifacts == nil || !bytes.Contains(payload, []byte(`"key"`)) {
		return payload
	}
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil {
		return payload
	}
	secs, _ := m["sections"].([]any)
	for _, x := range secs {
		sec, _ := x.(map[string]any)
		if k, _ := sec["key"].(string); k != "" && sec["type"] != "draft" {
			if u, err := s.Artifacts.PresignGet(ctx, k); err == nil {
				sec["url"] = u
			}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return out
}

func present(rep skills.Report) json.RawMessage {
	b, _ := json.Marshal(rep)
	return b
}

// Scan opens Gate S1 (QT-08 steps 1-5): the agent lists the CEO's product folder; without a paired PC in dev the
// cards come from the style playbooks only.
func (s *Service) Scan(ctx context.Context, note string) (*Report, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM studio_reports WHERE gate = 1 AND status = 'waiting')`).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, ErrBusy
	}
	dev, err := s.device(ctx, tx)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	if !dev && s.Mode != "agent" {
		var lessons int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM style_playbooks`).Scan(&lessons); err != nil {
			return nil, err
		}
		rep, _ := S1Report(nil, lessons, note, true)
		err = tx.QueryRow(ctx, `INSERT INTO studio_reports (gate, status, payload, note) VALUES (1, 'presented', $1, NULLIF($2,'')) RETURNING id`, present(rep), note).Scan(&id)
	} else {
		var job uuid.UUID
		in, _ := json.Marshal(map[string]any{"studio": true})
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, input) VALUES ('scan_assets', $1) RETURNING id`, in).Scan(&job); err != nil {
			return nil, err
		}
		err = tx.QueryRow(ctx, `INSERT INTO studio_reports (gate, status, agent_job_id, note) VALUES (1, 'waiting', $1, NULLIF($2,'')) RETURNING id`, job, note).Scan(&id)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Report(ctx, id)
}

type DecisionInput struct {
	Action      string            `json:"action"`
	OptionIndex *int              `json:"option_index"`
	PriceVND    *int              `json:"price_vnd"`
	Note        string            `json:"note"`
	Drafts      map[string]string `json:"drafts"`
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(name string) string {
	t := norm.NFD.String(strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(name, "đ", "d"), "Đ", "d")))
	var b strings.Builder
	for _, r := range t {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	s := strings.Trim(nonSlug.ReplaceAllString(b.String(), "-"), "-")
	if len(s) > 50 {
		s = strings.Trim(s[:50], "-")
	}
	if len(s) < 3 {
		s = "san-pham-" + s
	}
	return s
}

// Decide applies the CEO's decision on a presented report; every decision is recorded on the report (audit).
func (s *Service) Decide(ctx context.Context, id uuid.UUID, in DecisionInput, who Actor) (*Report, error) {
	in.Note = strings.TrimSpace(in.Note)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var gate, attempt int
	var status string
	var itemID *uuid.UUID
	var payload []byte
	err = tx.QueryRow(ctx, `SELECT gate, attempt, status, item_id, payload FROM studio_reports WHERE id = $1 FOR UPDATE`, id).Scan(&gate, &attempt, &status, &itemID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != "presented" {
		return nil, ErrNotOpen
	}
	if !Allowed(gate, in.Action) {
		return nil, ErrAction
	}
	if in.Action == "request_changes" && in.Note == "" {
		return nil, ErrNote
	}
	var it Item
	if itemID != nil {
		rows, err := tx.Query(ctx, `SELECT `+itemCols+` FROM studio_items WHERE id = $1 FOR UPDATE`, *itemID)
		if err != nil {
			return nil, err
		}
		if it, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Item]); err != nil {
			return nil, err
		}
	}
	var after func() error // work outside the transaction (bucket copy, catalog)
	switch {
	case in.Action == "cancel":
		if itemID != nil {
			if _, err := tx.Exec(ctx, `UPDATE studio_items SET status = 'closed', updated_at = NOW() WHERE id = $1`, *itemID); err != nil {
				return nil, err
			}
		}
	case in.Action == "request_changes":
		if err := s.again(ctx, tx, gate, attempt+1, itemID, it, in.Note); err != nil {
			return nil, err
		}
	case gate == 1:
		var data struct {
			Data struct {
				Cards []Card `json:"cards"`
			} `json:"data"`
		}
		_ = json.Unmarshal(payload, &data)
		if in.OptionIndex == nil || *in.OptionIndex < 0 || *in.OptionIndex >= len(data.Data.Cards) {
			return nil, ErrOption
		}
		c := data.Data.Cards[*in.OptionIndex]
		if in.PriceVND != nil {
			if *in.PriceVND < 1000 || *in.PriceVND > 100_000_000 {
				return nil, ErrPrice
			}
			c.PriceVND = *in.PriceVND
		}
		slug := slugify(c.Name)
		for n := 2; ; n++ {
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM studio_items WHERE slug = $1) OR EXISTS (SELECT 1 FROM products WHERE slug = $1)`, slug).Scan(&taken); err != nil {
				return nil, err
			}
			if !taken {
				break
			}
			slug = fmt.Sprintf("%s-%d", strings.TrimSuffix(slug, fmt.Sprintf("-%d", n-1)), n)
		}
		card, _ := json.Marshal(c)
		var nid uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO studio_items (slug, name, type, price_vnd, source_path, card) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
			slug, c.Name, c.Type, c.PriceVND, c.Source, card).Scan(&nid); err != nil {
			return nil, err
		}
		it = Item{ID: nid, Slug: slug, Name: c.Name, Type: c.Type, PriceVND: c.PriceVND, Semver: "1.0.0", Source: c.Source, Card: card}
		if err := s.packaging(ctx, tx, it, 1, ""); err != nil {
			return nil, err
		}
	case gate == 2:
		var res PackageResult
		_ = json.Unmarshal(payload, &struct {
			Data *PackageResult `json:"data"`
		}{&res})
		if res.Zip.Key == "" || (it.Type == "plugin" && res.TestedOn == "") {
			return nil, ErrPackage
		}
		item := it
		after = func() error { return s.publishDraft(ctx, item, res) }
		if _, err := tx.Exec(ctx, `UPDATE studio_items SET status = 's3', updated_at = NOW() WHERE id = $1`, it.ID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO studio_reports (item_id, gate, status, payload) VALUES ($1, 3, 'presented', $2)`, it.ID, present(S3Report(it, res.TestedOn, ""))); err != nil {
			return nil, err
		}
	case gate == 3:
		page := draftOr(payload, in.Drafts, "page")
		if len([]rune(page)) > 5000 {
			return nil, httpx.New(http.StatusBadRequest, "INVALID_DRAFTS", "Mô tả trang bán tối đa 5000 ký tự.")
		}
		if it.ProductID != nil {
			if _, err := tx.Exec(ctx, `UPDATE products SET description = $2, updated_at = NOW() WHERE id = $1`, *it.ProductID, page); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE studio_items SET status = 'listed', updated_at = NOW() WHERE id = $1`, it.ID); err != nil {
			return nil, err
		}
	case gate == 4:
		if _, err := tx.Exec(ctx, `UPDATE studio_items SET status = 'launched', updated_at = NOW() WHERE id = $1`, it.ID); err != nil {
			return nil, err
		}
	}
	drafts, _ := json.Marshal(in.Drafts)
	if _, err := tx.Exec(ctx, `UPDATE studio_reports SET status = 'decided', decision = $2, option_index = $3, decision_note = NULLIF($4,''), decided_by = $5,
		decided_ip = NULLIF($6,''), decided_at = NOW(), payload = CASE WHEN $7::jsonb = 'null'::jsonb THEN payload ELSE jsonb_set(payload, '{final_drafts}', $7::jsonb) END WHERE id = $1`,
		id, in.Action, in.OptionIndex, in.Note, who.UserID, who.IP, string(drafts)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if after != nil {
		if err := after(); err != nil {
			return nil, err
		}
	}
	return s.Report(ctx, id)
}

func draftOr(payload []byte, edited map[string]string, key string) string {
	if v := strings.TrimSpace(edited[key]); v != "" {
		return v
	}
	var p struct {
		Data struct {
			Drafts map[string]string `json:"drafts"`
		} `json:"data"`
	}
	_ = json.Unmarshal(payload, &p)
	return p.Data.Drafts[key]
}

// packaging queues the agent's package_product job and an S2 report waiting for it.
func (s *Service) packaging(ctx context.Context, tx pgx.Tx, it Item, attempt int, note string) error {
	in, _ := json.Marshal(map[string]any{"slug": it.Slug, "name": it.Name, "type": it.Type, "source": it.Source, "semver": it.Semver})
	var job uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, input) VALUES ('package_product', $1) RETURNING id`, in).Scan(&job); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE studio_items SET status = 'packaging', updated_at = NOW() WHERE id = $1`, it.ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO studio_reports (item_id, gate, attempt, status, agent_job_id, note) VALUES ($1, 2, $2, 'waiting', $3, NULLIF($4,''))`, it.ID, attempt, job, note)
	return err
}

// again: "yêu cầu sửa" redoes the same Gate (attempt + 1).
func (s *Service) again(ctx context.Context, tx pgx.Tx, gate, attempt int, itemID *uuid.UUID, it Item, note string) error {
	switch gate {
	case 1:
		job, _ := json.Marshal(map[string]any{"studio": true})
		dev, err := s.device(ctx, tx)
		if err != nil {
			return err
		}
		if !dev && s.Mode != "agent" {
			var lessons int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM style_playbooks`).Scan(&lessons); err != nil {
				return err
			}
			rep, _ := S1Report(nil, lessons, note, true)
			_, err := tx.Exec(ctx, `INSERT INTO studio_reports (gate, attempt, status, payload, note) VALUES (1, $1, 'presented', $2, $3)`, attempt, present(rep), note)
			return err
		}
		var jid uuid.UUID
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, input) VALUES ('scan_assets', $1) RETURNING id`, job).Scan(&jid); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO studio_reports (gate, attempt, status, agent_job_id, note) VALUES (1, $1, 'waiting', $2, $3)`, attempt, jid, note)
		return err
	case 2:
		return s.packaging(ctx, tx, it, attempt, note)
	case 3:
		var tested string
		_ = tx.QueryRow(ctx, `SELECT COALESCE(tested_on, '') FROM product_versions WHERE product_id = $1 ORDER BY created_at DESC LIMIT 1`, it.ProductID).Scan(&tested)
		_, err := tx.Exec(ctx, `INSERT INTO studio_reports (item_id, gate, attempt, status, payload, note) VALUES ($1, 3, $2, 'presented', $3, $4)`, it.ID, attempt, present(S3Report(it, tested, note)), note)
		return err
	case 4:
		rep, err := s.s4(ctx, tx, it, note)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO studio_reports (item_id, gate, attempt, status, payload, note) VALUES ($1, 4, $2, 'presented', $3, $4)`, it.ID, attempt, present(rep), note)
		return err
	case 5:
		rep, err := Weekly(ctx, tx, time.Now(), note)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO studio_reports (gate, attempt, status, payload, note) VALUES (5, $1, 'presented', $2, $3)`, attempt, present(rep), note)
		return err
	}
	return nil
}

// publishDraft copies the approved .zip into the products bucket and creates the catalog product as a DRAFT with a
// ready version (tested_on for plugins, BR-09). Opening the sale stays the CEO's own click (BR-03).
func (s *Service) publishDraft(ctx context.Context, it Item, r PackageResult) error {
	if s.Artifacts == nil || s.Products == nil || s.Catalog == nil {
		return ErrStore
	}
	body, _, err := s.Artifacts.Open(ctx, r.Zip.Key)
	if err != nil {
		return ErrStore
	}
	data, err := io.ReadAll(io.LimitReader(body, catalog.MaxZipBytes+1))
	body.Close()
	if err != nil {
		return ErrStore
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != r.Zip.SHA256 {
		return ErrPackage
	}
	var c Card
	_ = json.Unmarshal(it.Card, &c)
	pid := it.ProductID
	if pid == nil {
		p, err := s.Catalog.Create(ctx, catalog.ProductInput{Slug: it.Slug, Name: it.Name, Type: it.Type, PriceVND: int64(it.PriceVND), SupportedSoftware: strings.TrimPrefix(c.Software, "—")})
		if err != nil {
			return err
		}
		u, _ := uuid.Parse(p.ID)
		pid = &u
		if _, err := s.DB.Exec(ctx, `UPDATE studio_items SET product_id = $2 WHERE id = $1`, it.ID, u); err != nil {
			return err
		}
	}
	key := catalog.ObjectKey(it.Slug, it.Semver)
	if err := s.Products.Put(ctx, key, data, catalog.ZipContentType); err != nil {
		return ErrStore
	}
	tested := r.TestedOn
	if tested == "" {
		tested = "—"
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO product_versions (product_id, semver, s3_key, size_bytes, sha256, tested_on, notes, status, uploaded_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'ready',NOW()) ON CONFLICT (product_id, semver) DO UPDATE SET s3_key = EXCLUDED.s3_key, size_bytes = EXCLUDED.size_bytes,
		sha256 = EXCLUDED.sha256, tested_on = EXCLUDED.tested_on, status = 'ready', uploaded_at = NOW()`,
		*pid, it.Semver, key, len(data), r.Zip.SHA256, tested, "Đóng gói bởi Skill 07, duyệt ở Gate S2")
	return err
}

func (s *Service) s4(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, it Item, note string) (skills.Report, error) {
	var preview string
	_ = q.QueryRow(ctx, `SELECT COALESCE(j.result->>'preview_key', '') FROM studio_reports r JOIN agent_jobs j ON j.id = r.agent_job_id
		WHERE r.item_id = $1 AND r.gate = 2 AND j.status = 'done' ORDER BY r.attempt DESC LIMIT 1`, it.ID).Scan(&preview)
	url := strings.TrimRight(s.ShopURL, "/") + "/san-pham/" + it.Slug
	return S4Report(it, url, preview, note), nil
}

// Launch opens Gate S4 for a product the CEO has put on sale.
func (s *Service) Launch(ctx context.Context, itemID uuid.UUID) (*Report, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+itemCols+` FROM studio_items WHERE id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	it, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Item])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var active bool
	if it.ProductID != nil {
		_ = s.DB.QueryRow(ctx, `SELECT status = 'active' FROM products WHERE id = $1`, *it.ProductID).Scan(&active)
	}
	if !active {
		return nil, ErrNotActive
	}
	var open bool
	if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM studio_reports WHERE item_id = $1 AND gate = 4 AND status = 'presented')`, itemID).Scan(&open); err != nil {
		return nil, err
	}
	if open {
		return nil, ErrBusy
	}
	rep, err := s.s4(ctx, s.DB, it, "")
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	if err := s.DB.QueryRow(ctx, `INSERT INTO studio_reports (item_id, gate, attempt, status, payload) VALUES ($1, 4,
		(SELECT COALESCE(max(attempt), 0) + 1 FROM studio_reports WHERE item_id = $1 AND gate = 4), 'presented', $2) RETURNING id`, itemID, present(rep)).Scan(&id); err != nil {
		return nil, err
	}
	return s.Report(ctx, id)
}

// WeeklyNow opens Gate S5 now (the CEO's button); the worker also opens one when the last is older than 7 days.
func (s *Service) WeeklyNow(ctx context.Context) (*Report, error) {
	rep, err := Weekly(ctx, s.DB, time.Now(), "")
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	if err := s.DB.QueryRow(ctx, `INSERT INTO studio_reports (gate, status, payload) VALUES (5, 'presented', $1) RETURNING id`, present(rep)).Scan(&id); err != nil {
		return nil, err
	}
	return s.Report(ctx, id)
}

// Retry re-queues the agent job of a failed S1 / S2 report.
func (s *Service) Retry(ctx context.Context, id uuid.UUID) (*Report, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var gate, attempt int
	var status string
	var itemID *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT gate, attempt, status, item_id FROM studio_reports WHERE id = $1 FOR UPDATE`, id).Scan(&gate, &attempt, &status, &itemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != "failed" || gate > 2 {
		return nil, ErrNothingToRetry
	}
	if _, err := tx.Exec(ctx, `UPDATE studio_reports SET status = 'decided', decision = 'cancel', decided_at = NOW(), decision_note = 'Chạy lại' WHERE id = $1`, id); err != nil {
		return nil, err
	}
	var it Item
	if itemID != nil {
		rows, err := tx.Query(ctx, `SELECT `+itemCols+` FROM studio_items WHERE id = $1`, *itemID)
		if err != nil {
			return nil, err
		}
		if it, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Item]); err != nil {
			return nil, err
		}
	}
	if err := s.again(ctx, tx, gate, attempt, itemID, it, ""); err != nil {
		return nil, err
	}
	var nid uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM studio_reports WHERE gate = $1 AND status IN ('waiting','presented') ORDER BY created_at DESC LIMIT 1`, gate).Scan(&nid); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Report(ctx, nid)
}
