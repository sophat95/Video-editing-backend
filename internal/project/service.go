// Package project owns projects, gate reports, CEO decisions, the project log and the job outbox.
// Every decision, its log entry and the single job it opens are written in one transaction (BR-04).
package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/gate"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

var (
	ErrGateNotOpen     = httpx.New(http.StatusConflict, "GATE_NOT_OPEN", "Gate này chưa mở để duyệt.")
	ErrAlreadyDecided  = httpx.New(http.StatusConflict, "GATE_ALREADY_DECIDED", "Báo cáo này đã có quyết định.")
	ErrProjectFinal    = httpx.New(http.StatusConflict, "PROJECT_FINAL", "Dự án đã Hoàn tất hoặc Đóng.")
	ErrInvalidDecision = httpx.New(http.StatusBadRequest, "INVALID_DECISION", "Quyết định phải là approve, select_option, request_changes hoặc cancel.")
	ErrActionNotHere   = httpx.New(http.StatusBadRequest, "ACTION_NOT_ALLOWED", "Gate này không nhận hành động đó.")
	ErrOptionRequired  = httpx.New(http.StatusBadRequest, "OPTION_REQUIRED", "Chọn một phương án hợp lệ.")
	ErrNoteRequired    = httpx.New(http.StatusBadRequest, "NOTE_REQUIRED", "Ghi rõ cần sửa gì.")
	ErrFootageRequired = httpx.New(http.StatusUnprocessableEntity, "FOOTAGE_REQUIRED", "Khách đồng ý thì cần đường dẫn footage trên máy dựng.")
	ErrBadPath         = httpx.New(http.StatusUnprocessableEntity, "INVALID_PATH", "Đường dẫn phải là đường dẫn tuyệt đối trên máy dựng.")
	ErrProjectNotFound = httpx.New(http.StatusNotFound, "PROJECT_NOT_FOUND", "Không tìm thấy dự án.")
	ErrPriceNotDefined = httpx.New(http.StatusUnprocessableEntity, "PRICE_NOT_DEFINED", "Ngách này chưa có giá chuẩn: sếp nhập giá tay (USD) khi chốt gói.")
	ErrBadProposal     = httpx.New(http.StatusBadRequest, "INVALID_PROPOSAL", "Nội dung proposal hoặc giá nhập tay không hợp lệ.")
	ErrStoreFailed     = httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Không lưu được file proposal. Gói chưa được chốt, sếp thử lại sau.")
)

// ObjectStore saves artifacts to MinIO (storage.Client). nil in tests that do not reach Gate 2.
type ObjectStore interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
	PresignGet(ctx context.Context, key string) (string, error)
}

type Service struct {
	DB    *pgxpool.Pool
	Store ObjectStore
}

// rejectQueuedJobs skips jobs a worker has already locked: the worker locks job then project, so waiting on
// them here (project already locked) would deadlock. The worker then sees the closed status and rejects the job.
const rejectQueuedJobs = `UPDATE jobs SET status = 'rejected', error = 'project closed', finished_at = clock_timestamp()
	WHERE id IN (SELECT id FROM jobs WHERE project_id = $1 AND status IN ('queued', 'waiting', 'ai') FOR UPDATE SKIP LOCKED)`

// maxBudgetUSD is the largest value budget_usd NUMERIC(10,2) can hold.
const maxBudgetUSD = 99_999_999.99

// hasNUL reports a NUL byte, which PostgreSQL TEXT/JSONB cannot store.
func hasNUL(ss ...string) bool {
	for _, s := range ss {
		if strings.IndexByte(s, 0) >= 0 {
			return true
		}
	}
	return false
}

type Project struct {
	ID            uuid.UUID         `json:"id"`
	Code          string            `json:"code"`
	Client        string            `json:"client"`
	Niche         string            `json:"niche"`
	Job           string            `json:"job"`
	BudgetUSD     *float64          `json:"budget_usd"`
	Status        gate.Status       `json:"status"`
	StatusLabel   string            `json:"status_label"`
	OpenGate      int               `json:"open_gate"`
	Package       *string           `json:"package"`
	Direction     *string           `json:"direction"`
	ClientSpecs   map[string]string `json:"client_specs"`
	FootagePath   *string           `json:"footage_path"`
	ReferencePath *string           `json:"reference_path"`
	ClosedReason  *string           `json:"closed_reason"`
	Attempt       int               `json:"attempt"`
	Pending       bool              `json:"report_pending"`
	LastJob       *JobState         `json:"last_job"` // latest Skill job; message only while waiting / in the AI step / failed
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
}

type JobState struct {
	Kind    string  `json:"kind"`
	Status  string  `json:"status"` // queued | running | waiting (editing PC) | ai (Whisper/Vision) | done | failed | rejected
	Message *string `json:"message"`
}

type Report struct {
	ID        uuid.UUID       `json:"id"`
	Gate      int             `json:"gate"`
	Attempt   int             `json:"attempt"`
	Payload   json.RawMessage `json:"payload"`
	DecidedAt *time.Time      `json:"decided_at"`
	CreatedAt time.Time       `json:"created_at"`
}

const projectCols = `p.id, p.code, p.client, p.niche, p.job, p.budget_usd::float8, p.status, p.package, p.direction, p.client_specs,
	p.footage_path, p.reference_path, p.closed_reason, p.created_at, p.updated_at,
	COALESCE((SELECT max(attempt) FROM gate_reports r WHERE r.project_id = p.id AND r.gate = CASE p.status
		WHEN 'g1' THEN 1 WHEN 'g2' THEN 2 WHEN 'g3' THEN 3 WHEN 'g4' THEN 4 WHEN 'g5' THEN 5 WHEN 'g6' THEN 6 ELSE 0 END), 0),
	EXISTS (SELECT 1 FROM jobs j WHERE j.project_id = p.id AND j.status IN ('queued', 'running', 'waiting', 'ai')),
	lj.kind, lj.status, CASE WHEN lj.status IN ('waiting', 'ai', 'failed') THEN (SELECT e.message FROM project_events e WHERE e.project_id = p.id
		AND e.kind IN ('waiting', 'skill_error', 'ai_error') AND e.detail->>'job_id' = lj.id::text ORDER BY e.id DESC LIMIT 1) END`

// projectFrom joins the latest Skill job of each project (used with projectCols).
const projectFrom = ` FROM projects p LEFT JOIN LATERAL (SELECT j.id, j.kind, j.status FROM jobs j WHERE j.project_id = p.id
	ORDER BY j.created_at DESC LIMIT 1) lj ON true`

func scanProject(row pgx.Row) (*Project, error) {
	p := &Project{}
	var specs []byte
	var jobKind, jobStatus, jobMsg *string
	err := row.Scan(&p.ID, &p.Code, &p.Client, &p.Niche, &p.Job, &p.BudgetUSD, &p.Status, &p.Package, &p.Direction, &specs,
		&p.FootagePath, &p.ReferencePath, &p.ClosedReason, &p.CreatedAt, &p.UpdatedAt, &p.Attempt, &p.Pending, &jobKind, &jobStatus, &jobMsg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	p.ClientSpecs = map[string]string{}
	_ = json.Unmarshal(specs, &p.ClientSpecs)
	p.StatusLabel = gate.Labels[p.Status]
	p.OpenGate = gate.OpenGate(p.Status)
	if jobKind != nil && jobStatus != nil {
		p.LastJob = &JobState{Kind: *jobKind, Status: *jobStatus, Message: jobMsg}
	}
	return p, nil
}

// List filters: open (default), done, closed, all.
func (s *Service) List(ctx context.Context, filter string) ([]Project, error) {
	where := map[string]string{"open": "p.status NOT IN ('done','closed')", "done": "p.status = 'done'", "closed": "p.status = 'closed'", "all": "true"}[filter]
	if where == "" {
		where = "p.status NOT IN ('done','closed')"
	}
	rows, err := s.DB.Query(ctx, `SELECT `+projectCols+projectFrom+` WHERE `+where+` ORDER BY p.updated_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Project, error) {
	return scanProject(s.DB.QueryRow(ctx, `SELECT `+projectCols+projectFrom+` WHERE p.id = $1`, id))
}

// LatestReport returns the newest attempt for a gate, or nil.
func (s *Service) LatestReport(ctx context.Context, id uuid.UUID, g int) (*Report, error) {
	r := &Report{}
	err := s.DB.QueryRow(ctx, `SELECT id, gate, attempt, payload, decided_at, created_at FROM gate_reports
		WHERE project_id = $1 AND gate = $2 ORDER BY attempt DESC LIMIT 1`, id, g).
		Scan(&r.ID, &r.Gate, &r.Attempt, &r.Payload, &r.DecidedAt, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		r.Payload = s.withImageURLs(ctx, r.Payload)
	}
	return r, err
}

type CreateInput struct {
	Client    string  `json:"client"`
	Niche     string  `json:"niche"`
	Job       string  `json:"job"`
	BudgetUSD float64 `json:"budget_usd"`
}

var codeSafe = regexp.MustCompile(`[^A-Za-z0-9]+`)

// Create opens a project at "Chờ Gate 1" and queues Skill 01. Until wave 4 (lead scans) this is how
// projects enter the system; the Gate 1 report is produced by the fake Skill 01.
func (s *Service) Create(ctx context.Context, in CreateInput, now time.Time) (*Project, error) {
	in.Client, in.Job = strings.TrimSpace(in.Client), strings.TrimSpace(in.Job)
	if in.Client == "" || in.Job == "" || len(in.Client) > 120 || len(in.Job) > 500 || in.BudgetUSD < 0 || in.BudgetUSD > maxBudgetUSD || hasNUL(in.Client, in.Job) {
		return nil, httpx.ErrBadRequest
	}
	switch in.Niche {
	case "UI Motion", "VFX / Blender 3D", "Real Estate", "Talking Head":
	default:
		return nil, httpx.ErrBadRequest
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	id, err := insertProject(ctx, tx, in, gate.G1, now)
	if err != nil {
		return nil, err
	}
	if err := event(ctx, tx, id, "created", "ceo", "Tạo hồ sơ dự án. Xếp Skill 01 để trình Gate 1.", nil); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO jobs (project_id, kind) VALUES ($1, 'skill_01')`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// insertProject picks a free code YYYY-MM_Client(_N) and inserts the project at status st.
func insertProject(ctx context.Context, tx pgx.Tx, in CreateInput, st gate.Status, now time.Time) (uuid.UUID, error) {
	client := strings.Trim(codeSafe.ReplaceAllString(in.Client, "_"), "_")
	if client == "" {
		client = "Client"
	}
	base := fmt.Sprintf("%s_%s", now.Format("2006-01"), client)
	var id uuid.UUID
	code := base
	for i := 2; ; i++ {
		err := tx.QueryRow(ctx, `INSERT INTO projects (code, client, niche, job, budget_usd, status) VALUES ($1,$2,$3,$4,NULLIF($5::numeric,0),$6)
			ON CONFLICT (code) DO NOTHING RETURNING id`, code, in.Client, in.Niche, in.Job, in.BudgetUSD, string(st)).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) || i > 50 {
			return uuid.Nil, err
		}
		code = fmt.Sprintf("%s_%d", base, i)
	}
}

// FromLead is a project opened by a Gate 1 decision on a lead scan (wave 4).
type FromLead struct {
	CreateInput
	Report      json.RawMessage // the scan's Gate 1 report, kept as the project's Gate 1 history
	OptionIndex int
	LeadRef     string // "Reddit · t3_abc" for the log
	ScanID      uuid.UUID
}

// CreateFromLead runs inside the caller's transaction: the project starts at "Chờ Gate 2" with its Gate 1
// report and decision already recorded (append-only, like any Gate), and Skill 02 queued (D4-06, BR-04).
func CreateFromLead(ctx context.Context, tx pgx.Tx, in FromLead, who Actor, now time.Time) (uuid.UUID, error) {
	out, err := gate.Decide(gate.G1, 1, gate.SelectOption)
	if err != nil {
		return uuid.Nil, err
	}
	if len(in.Job) > 500 {
		in.Job = string([]rune(in.Job)[:400])
	}
	if len(in.Client) > 120 {
		in.Client = string([]rune(in.Client)[:100])
	}
	if in.BudgetUSD < 0 || in.BudgetUSD > maxBudgetUSD {
		in.BudgetUSD = 0
	}
	id, err := insertProject(ctx, tx, in.CreateInput, out.Next, now)
	if err != nil {
		return uuid.Nil, err
	}
	var reportID uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO gate_reports (project_id, gate, attempt, payload, decided_at) VALUES ($1, 1, 1, $2, NOW()) RETURNING id`,
		id, []byte(in.Report)).Scan(&reportID); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gate_decisions (report_id, project_id, gate, action, option_index, user_id, ip) VALUES ($1,$2,1,'select_option',$3,$4,$5)`,
		reportID, id, in.OptionIndex, who.UserID, ipOrNil(who.IP)); err != nil {
		return uuid.Nil, err
	}
	if err := event(ctx, tx, id, "created", "ceo", fmt.Sprintf("Tạo hồ sơ dự án từ lead %s (lần quét %s).", in.LeadRef, in.ScanID.String()[:8]),
		map[string]any{"scan_id": in.ScanID, "lead": in.LeadRef}); err != nil {
		return uuid.Nil, err
	}
	opt := in.OptionIndex
	if err := event(ctx, tx, id, "decision", "ceo", decisionMessage(1, gate.SelectOption, &opt, "", out), map[string]any{
		"gate": 1, "action": gate.SelectOption, "option_index": opt, "attempt": 1, "ip": who.IP, "next_status": out.Next, "job": out.Job}); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO jobs (project_id, kind) VALUES ($1, $2)`, id, out.Job); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

type Actor struct {
	UserID uuid.UUID
	IP     string
}

type DecisionInput struct {
	Action      string `json:"action"`
	OptionIndex *int   `json:"option_index"`
	Note        string `json:"note"`
	// Gate 2 only: the CEO's edited proposal (empty = the draft as presented) and the price typed by hand
	// when the niche has no standard price (QT-03 E4, GD-04).
	ProposalText   string   `json:"proposal_text"`
	ManualPriceUSD *float64 `json:"manual_price_usd"`
	// Gate 6 only: drafts the CEO edited (delivery, followup, linkedin, facebook, x); missing = as presented.
	Drafts map[string]string `json:"drafts"`
}

// Decide applies a CEO decision. Rejected attempts are logged too (E2/E3), outside the failed transaction.
func (s *Service) Decide(ctx context.Context, id uuid.UUID, g int, in DecisionInput, who Actor) (*Project, error) {
	err := s.decide(ctx, id, g, in, who)
	var he *httpx.Error
	if errors.As(err, &he) && he != ErrProjectNotFound {
		msg := fmt.Sprintf("Từ chối quyết định Gate %d (%q): %s", g, in.Action, he.Message)
		_ = event(context.WithoutCancel(ctx), s.DB, id, "decision_rejected", "ceo", msg, map[string]any{"gate": g, "action": in.Action, "code": he.Code, "ip": who.IP})
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func (s *Service) decide(ctx context.Context, id uuid.UUID, g int, in DecisionInput, who Actor) error {
	action, ok := gate.ParseAction(in.Action)
	if !ok {
		return ErrInvalidDecision
	}
	if hasNUL(in.Note, in.ProposalText) {
		return httpx.ErrBadRequest
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	p, err := scanProject(tx.QueryRow(ctx, `SELECT `+projectCols+projectFrom+` WHERE p.id = $1 FOR UPDATE OF p`, id))
	if err != nil {
		return err
	}
	out, err := gate.Decide(p.Status, g, action)
	switch {
	case errors.Is(err, gate.ErrFinal):
		return ErrProjectFinal
	case errors.Is(err, gate.ErrGateNotOpen):
		return ErrGateNotOpen
	case errors.Is(err, gate.ErrActionNotAllowed):
		return ErrActionNotHere
	case err != nil:
		return err
	}
	var rep Report
	var optionCount int
	err = tx.QueryRow(ctx, `SELECT id, attempt, decided_at, COALESCE((payload->>'option_count')::int, 0), payload FROM gate_reports
		WHERE project_id = $1 AND gate = $2 ORDER BY attempt DESC LIMIT 1 FOR UPDATE`, id, g).Scan(&rep.ID, &rep.Attempt, &rep.DecidedAt, &optionCount, &rep.Payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.New(http.StatusConflict, "GATE_NOT_OPEN", fmt.Sprintf("Báo cáo Gate %d chưa có (Skill đang chạy).", g))
	}
	if err != nil {
		return err
	}
	if rep.DecidedAt != nil {
		return ErrAlreadyDecided
	}
	note := strings.TrimSpace(in.Note)
	if len(note) > 2000 {
		return httpx.ErrBadRequest
	}
	var opt *int
	switch action {
	case gate.SelectOption:
		if in.OptionIndex == nil || *in.OptionIndex < 0 || *in.OptionIndex >= optionCount {
			return ErrOptionRequired
		}
		opt = in.OptionIndex
	case gate.RequestChanges:
		if note == "" {
			return ErrNoteRequired
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gate_decisions (report_id, project_id, gate, action, option_index, note, user_id, ip)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8)`, rep.ID, id, g, string(action), opt, note, who.UserID, ipOrNil(who.IP)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE gate_reports SET decided_at = NOW() WHERE id = $1`, rep.ID); err != nil {
		return err
	}
	set := `status = $2, updated_at = NOW()`
	args := []any{id, string(out.Next)}
	if action == gate.SelectOption && g == 2 {
		label, err := s.finalizeProposal(ctx, tx, p, rep.Attempt, *opt, in)
		if err != nil {
			return err
		}
		set += ", package = $3"
		args = append(args, label)
	} else if action == gate.SelectOption && g == 3 {
		label, err := optionTitle(ctx, tx, rep.ID, *opt)
		if err != nil {
			return err
		}
		col := "direction"
		set += ", " + col + " = $3"
		args = append(args, label)
	}
	if action == gate.Approve && g == 6 {
		if err := s.finalizeDelivery(ctx, tx, p, rep.Payload, in.Drafts); err != nil {
			return err
		}
	}
	if action == gate.Cancel {
		set += ", closed_reason = $3"
		args = append(args, "CEO hủy ở Gate "+fmt.Sprint(g))
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET `+set+` WHERE id = $1`, args...); err != nil {
		return err
	}
	if action == gate.Cancel {
		if _, err := tx.Exec(ctx, rejectQueuedJobs, id); err != nil {
			return err
		}
	}
	attempt := 1
	if action == gate.RequestChanges {
		attempt = rep.Attempt + 1
	}
	if out.Job != "" {
		payload, _ := json.Marshal(map[string]any{"change_note": note})
		if _, err := tx.Exec(ctx, `INSERT INTO jobs (project_id, kind, attempt, payload) VALUES ($1,$2,$3,$4)`, id, out.Job, attempt, payload); err != nil {
			return err
		}
	}
	if err := event(ctx, tx, id, "decision", "ceo", decisionMessage(g, action, opt, note, out), map[string]any{
		"gate": g, "action": action, "option_index": opt, "attempt": rep.Attempt, "ip": who.IP, "next_status": out.Next, "job": out.Job}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func optionTitle(ctx context.Context, tx pgx.Tx, reportID uuid.UUID, i int) (string, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT payload FROM gate_reports WHERE id = $1`, reportID).Scan(&raw); err != nil {
		return "", err
	}
	var p struct {
		Sections []struct {
			Type    string `json:"type"`
			Options []struct {
				Title string `json:"title"`
			} `json:"options"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	for _, sec := range p.Sections {
		if sec.Type == "options" && i < len(sec.Options) {
			t := sec.Options[i].Title
			if dot := strings.Index(t, ". "); dot >= 0 && dot < 4 {
				t = t[dot+2:]
			}
			return t, nil
		}
	}
	return fmt.Sprintf("Phương án %d", i+1), nil
}

func decisionMessage(g int, a gate.Action, opt *int, note string, out gate.Outcome) string {
	next := gate.Labels[out.Next]
	switch a {
	case gate.SelectOption:
		return fmt.Sprintf("Gate %d: CEO chọn phương án %d. Chuyển sang %s.", g, *opt+1, next)
	case gate.RequestChanges:
		return fmt.Sprintf("Gate %d: CEO yêu cầu sửa: %s. Chạy lại Skill và trình lại Gate này.", g, note)
	case gate.Cancel:
		return fmt.Sprintf("Gate %d: CEO hủy dự án. Chuyển sang Đóng.", g)
	}
	return fmt.Sprintf("Gate %d: CEO duyệt. Chuyển sang %s.", g, next)
}

type ClientResponseInput struct {
	Answer        string            `json:"answer"` // agree | decline
	FootagePath   string            `json:"footage_path"`
	ReferencePath string            `json:"reference_path"`
	Specs         map[string]string `json:"client_specs"`
	// FigmaURL: UI Motion jobs export frames at Skill 04 (QT-05 step 9). Kept in client_specs["figma_url"].
	FigmaURL string `json:"figma_url"`
}

var (
	figmaURL       = regexp.MustCompile(`^https://(www\.)?figma\.com/(design|file|proto)/[A-Za-z0-9]{10,64}(/[^\s<>"]*)?$`)
	ErrBadFigmaURL = httpx.New(http.StatusUnprocessableEntity, "INVALID_FIGMA_URL", "Link Figma phải có dạng https://www.figma.com/design/<mã file>/...")
)

var absPath = regexp.MustCompile(`^([A-Za-z]:[\\/]|/)[^\x00<>|"?*]*$`)

// ClientResponse records the client's answer after Gate 2 (M3.3). Agree needs the footage path (D3-06).
func (s *Service) ClientResponse(ctx context.Context, id uuid.UUID, in ClientResponseInput, who Actor) (*Project, error) {
	if in.Answer != "agree" && in.Answer != "decline" {
		return nil, httpx.New(http.StatusBadRequest, "INVALID_ANSWER", "Trả lời phải là agree hoặc decline.")
	}
	agree := in.Answer == "agree"
	for _, v := range in.Specs {
		if hasNUL(v) {
			return nil, httpx.ErrBadRequest
		}
	}
	footage, ref := strings.TrimSpace(in.FootagePath), strings.TrimSpace(in.ReferencePath)
	if agree {
		if footage == "" {
			s.rejected(ctx, id, "client_response", ErrFootageRequired, who)
			return nil, ErrFootageRequired
		}
		if !absPath.MatchString(footage) || strings.Contains(footage, "..") || (ref != "" && (!absPath.MatchString(ref) || strings.Contains(ref, ".."))) {
			s.rejected(ctx, id, "client_response", ErrBadPath, who)
			return nil, ErrBadPath
		}
	}
	specs := map[string]string{}
	for _, k := range []string{"ratio", "resolution", "language"} {
		if v := strings.TrimSpace(in.Specs[k]); v != "" && len(v) <= 40 {
			specs[k] = v
		}
	}
	if f := strings.TrimSpace(in.FigmaURL); agree && f != "" {
		if len(f) > 500 || !figmaURL.MatchString(f) {
			s.rejected(ctx, id, "client_response", ErrBadFigmaURL, who)
			return nil, ErrBadFigmaURL
		}
		specs["figma_url"] = f
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	p, err := scanProject(tx.QueryRow(ctx, `SELECT `+projectCols+projectFrom+` WHERE p.id = $1 FOR UPDATE OF p`, id))
	if err != nil {
		return nil, err
	}
	out, err := gate.ClientResponse(p.Status, agree)
	if err != nil {
		_ = tx.Rollback(ctx) // release the row lock before logging on another connection
		s.rejected(ctx, id, "client_response", ErrGateNotOpen, who)
		return nil, ErrGateNotOpen
	}
	specsJSON, _ := json.Marshal(specs)
	if agree {
		_, err = tx.Exec(ctx, `UPDATE projects SET status = $2, footage_path = $3, reference_path = NULLIF($4,''), client_specs = $5, updated_at = NOW() WHERE id = $1`,
			id, string(out.Next), footage, ref, specsJSON)
	} else {
		_, err = tx.Exec(ctx, `UPDATE projects SET status = $2, closed_reason = 'Khách từ chối', updated_at = NOW() WHERE id = $1`, id, string(out.Next))
	}
	if err != nil {
		return nil, err
	}
	if out.Job != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO jobs (project_id, kind) VALUES ($1,$2)`, id, out.Job); err != nil {
			return nil, err
		}
	}
	msg := "CEO báo khách từ chối. Dự án chuyển Đóng."
	if agree {
		msg = fmt.Sprintf("CEO báo khách đồng ý. Footage: %s. Mở Skill 03.", footage)
	}
	if err := event(ctx, tx, id, "client_response", "ceo", msg, map[string]any{"answer": in.Answer, "client_specs": specs, "ip": who.IP}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Cancel closes a project from any state before Done (D3-06).
func (s *Service) Cancel(ctx context.Context, id uuid.UUID, reason string, who Actor) (*Project, error) {
	if hasNUL(reason) || len(strings.TrimSpace(reason)) > 500 {
		return nil, httpx.ErrBadRequest
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	p, err := scanProject(tx.QueryRow(ctx, `SELECT `+projectCols+projectFrom+` WHERE p.id = $1 FOR UPDATE OF p`, id))
	if err != nil {
		return nil, err
	}
	if gate.CancelFrom(p.Status) != nil {
		_ = tx.Rollback(ctx) // release the row lock before logging on another connection
		s.rejected(ctx, id, "cancel", ErrProjectFinal, who)
		return nil, ErrProjectFinal
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "CEO hủy dự án"
	}
	if len(reason) > 500 {
		return nil, httpx.ErrBadRequest
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET status = 'closed', closed_reason = $2, updated_at = NOW() WHERE id = $1`, id, reason); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, rejectQueuedJobs, id); err != nil {
		return nil, err
	}
	if err := event(ctx, tx, id, "cancelled", "ceo", fmt.Sprintf("CEO hủy dự án khi đang %s. Chuyển sang Đóng.", gate.Labels[p.Status]),
		map[string]any{"from": p.Status, "reason": reason, "ip": who.IP}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func (s *Service) rejected(ctx context.Context, id uuid.UUID, what string, e *httpx.Error, who Actor) {
	_ = event(context.WithoutCancel(ctx), s.DB, id, "decision_rejected", "ceo", fmt.Sprintf("Từ chối thao tác %s: %s", what, e.Message),
		map[string]any{"code": e.Code, "ip": who.IP})
}

type Event struct {
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	Actor     string          `json:"actor"`
	Message   string          `json:"message"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

type Decision struct {
	Gate        int       `json:"gate"`
	Attempt     int       `json:"attempt"`
	Action      string    `json:"action"`
	OptionIndex *int      `json:"option_index"`
	Note        *string   `json:"note"`
	IP          *string   `json:"ip"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Service) Events(ctx context.Context, id uuid.UUID) ([]Event, []Decision, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT id, kind, actor, message, detail, created_at FROM project_events WHERE project_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, nil, err
	}
	events := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Kind, &e.Actor, &e.Message, &e.Detail, &e.CreatedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		events = append(events, e)
	}
	rows.Close()
	rows, err = s.DB.Query(ctx, `SELECT d.gate, r.attempt, d.action, d.option_index, d.note, host(d.ip), d.created_at
		FROM gate_decisions d JOIN gate_reports r ON r.id = d.report_id WHERE d.project_id = $1 ORDER BY d.created_at`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	decisions := []Decision{}
	for rows.Next() {
		var d Decision
		var opt *int16
		if err := rows.Scan(&d.Gate, &d.Attempt, &d.Action, &opt, &d.Note, &d.IP, &d.CreatedAt); err != nil {
			return nil, nil, err
		}
		if opt != nil {
			v := int(*opt)
			d.OptionIndex = &v
		}
		decisions = append(decisions, d)
	}
	return events, decisions, rows.Err()
}

type UsageRow struct {
	Step      string    `json:"step"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	TokensIn  int       `json:"tokens_in"`
	TokensOut int       `json:"tokens_out"`
	CostUSD   float64   `json:"cost_usd"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Service) AIUsage(ctx context.Context, id uuid.UUID) ([]UsageRow, float64, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, 0, err
	}
	rows, err := s.DB.Query(ctx, `SELECT step, provider, model, tokens_in, tokens_out, cost_usd::float8, created_at FROM ai_usage WHERE project_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, total := []UsageRow{}, 0.0
	for rows.Next() {
		var u UsageRow
		if err := rows.Scan(&u.Step, &u.Provider, &u.Model, &u.TokensIn, &u.TokensOut, &u.CostUSD, &u.CreatedAt); err != nil {
			return nil, 0, err
		}
		total += u.CostUSD
		out = append(out, u)
	}
	return out, total, rows.Err()
}

// Execer is satisfied by *pgxpool.Pool and pgx.Tx.
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// LogEvent appends to the project log (used by the worker as well).
func LogEvent(ctx context.Context, db Execer, id uuid.UUID, kind, actor, msg string, detail map[string]any) error {
	return event(ctx, db, id, kind, actor, msg, detail)
}

func event(ctx context.Context, db Execer, id uuid.UUID, kind, actor, msg string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	b, _ := json.Marshal(detail)
	_, err := db.Exec(ctx, `INSERT INTO project_events (project_id, kind, actor, message, detail) VALUES ($1,$2,$3,$4,$5)`, id, kind, actor, msg, b)
	return err
}

func ipOrNil(ip string) any {
	if net.ParseIP(ip) == nil {
		return nil
	}
	return ip
}
