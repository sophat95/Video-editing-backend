package lead

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
	"github.com/sophat95/Video-editing-backend/internal/project"
)

var (
	ErrScanRunning    = httpx.New(http.StatusConflict, "SCAN_IN_PROGRESS", "Đang có một lần quét chạy. Chờ lần đó xong rồi quét tiếp.")
	ErrScanNotFound   = httpx.New(http.StatusNotFound, "SCAN_NOT_FOUND", "Không tìm thấy lần quét.")
	ErrGateNotOpen    = httpx.New(http.StatusConflict, "GATE_NOT_OPEN", "Lần quét chưa xong, Gate 1 chưa mở.")
	ErrAlreadyDecided = httpx.New(http.StatusConflict, "GATE_ALREADY_DECIDED", "Lần quét này đã có quyết định.")
	ErrInvalidAction  = httpx.New(http.StatusBadRequest, "INVALID_DECISION", "Gate 1 nhận select_option (chọn kèo) hoặc cancel (bỏ qua lần quét).")
	ErrLeadClosed     = httpx.New(http.StatusConflict, "LEAD_CLOSED", "Kèo này đã đóng, sếp chọn kèo khác ạ.")
	ErrDuplicateLead  = httpx.New(http.StatusConflict, "LEAD_DUPLICATE", "Job này đã có trong hệ thống.")
	ErrBadUpwork      = httpx.New(http.StatusBadRequest, "INVALID_LEAD", "Cần link job Upwork (https://www.upwork.com/...) và tiêu đề.")
)

func optionOutOfRange(n int) *httpx.Error {
	if n == 0 {
		return httpx.New(http.StatusBadRequest, "OPTION_REQUIRED", "Lần quét này không có kèo nào để chọn.")
	}
	return httpx.New(http.StatusBadRequest, "OPTION_REQUIRED", fmt.Sprintf("Chỉ có kèo 1 đến %d.", n))
}

type Service struct {
	DB      *pgxpool.Pool
	Sources []Source
	Scorer  Scorer
	Log     *slog.Logger
	Now     func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) scorer() Scorer {
	if s.Scorer != nil {
		return s.Scorer
	}
	return RuleScorer{}
}

// ---- Upwork paste (BR-04, GD-01) ----

type UpworkInput struct {
	URL         string   `json:"url"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Client      string   `json:"client"`
	Budget      *float64 `json:"budget"`
	BudgetType  string   `json:"budget_type"`
	ClientSpend *float64 `json:"client_spend_usd"`
	Rating      *float64 `json:"client_rating"`
	Deadline    string   `json:"deadline"`
}

var upworkID = regexp.MustCompile(`~0?[0-9a-z]{8,}`)

// UpworkExternalID uses the job id in the link (~01abc...), or a hash of the link without query string.
func UpworkExternalID(u *url.URL) string {
	if m := upworkID.FindString(strings.ToLower(u.Path)); m != "" {
		return m
	}
	h := sha256.Sum256([]byte(strings.ToLower(u.Host + strings.TrimRight(u.Path, "/"))))
	return "h" + hex.EncodeToString(h[:8])
}

func validUpwork(in *UpworkInput) (*url.URL, error) {
	in.URL, in.Title, in.Description, in.Client = strings.TrimSpace(in.URL), strings.TrimSpace(in.Title), strings.TrimSpace(in.Description), strings.TrimSpace(in.Client)
	u, err := url.Parse(in.URL)
	if err != nil || u.Scheme != "https" || (u.Host != "www.upwork.com" && u.Host != "upwork.com") || len(in.URL) > 500 {
		return nil, ErrBadUpwork
	}
	if in.Title == "" || len([]rune(in.Title)) > 300 || len([]rune(in.Description)) > 20000 || len([]rune(in.Client)) > 120 ||
		strings.ContainsRune(in.Title+in.Description+in.Client, 0) {
		return nil, ErrBadUpwork
	}
	switch in.BudgetType {
	case "", "video", "hour", "fixed":
	default:
		return nil, ErrBadUpwork
	}
	if (in.Budget != nil && (*in.Budget < 0 || *in.Budget > 9_999_999)) || (in.ClientSpend != nil && (*in.ClientSpend < 0 || *in.ClientSpend > 9_999_999_999)) ||
		(in.Rating != nil && (*in.Rating < 0 || *in.Rating > 5)) {
		return nil, ErrBadUpwork
	}
	if in.Deadline != "" {
		if _, err := time.Parse("2006-01-02", in.Deadline); err != nil {
			return nil, ErrBadUpwork
		}
	}
	return u, nil
}

// PasteUpwork stores a job the CEO pasted. It waits in the inbox and goes through the same rules and
// scoring as fetched jobs at the next scan (D4-05).
func (s *Service) PasteUpwork(ctx context.Context, in UpworkInput) (*Lead, error) {
	u, err := validUpwork(&in)
	if err != nil {
		return nil, err
	}
	if in.Budget == nil {
		in.Budget, in.BudgetType = ParseBudget(in.Title + " " + in.Description)
	} else if in.BudgetType == "" {
		in.BudgetType = "fixed"
	}
	raw := Raw{Source: "upwork", ExternalID: UpworkExternalID(u), URL: in.URL, Title: in.Title, Description: in.Description, Client: in.Client,
		Budget: in.Budget, BudgetType: in.BudgetType, ClientSpend: in.ClientSpend, Rating: in.Rating, Deadline: in.Deadline}
	id, err := insertLead(ctx, s.DB, raw, nil, "inbox", Fingerprint(raw.Title))
	if err != nil {
		return nil, err
	}
	if id == uuid.Nil {
		return nil, ErrDuplicateLead
	}
	return s.lead(ctx, id)
}

type Execer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// insertLead returns uuid.Nil when (source, external_id) already exists.
func insertLead(ctx context.Context, db Execer, r Raw, scan *uuid.UUID, status, fp string) (uuid.UUID, error) {
	rawJSON, _ := json.Marshal(r)
	var deadline any
	if r.Deadline != "" {
		deadline = r.Deadline
	}
	var bt any
	if r.BudgetType != "" && r.Budget != nil {
		bt = r.BudgetType
	}
	var id uuid.UUID
	err := db.QueryRow(ctx, `INSERT INTO leads (scan_run_id, source, external_id, fingerprint, url, title, description, client, budget, budget_type,
		client_spend_usd, client_rating, deadline, posted_at, status, raw)
		VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (source, external_id) DO NOTHING RETURNING id`,
		scan, r.Source, r.ExternalID, fp, r.URL, r.Title, r.Description, r.Client, r.Budget, bt, r.ClientSpend, r.Rating, deadline, r.PostedAt, status, rawJSON).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return id, err
}

// ---- Lead view ----

type Lead struct {
	ID          uuid.UUID  `json:"id"`
	Source      string     `json:"source"`
	SourceLabel string     `json:"source_label"`
	ExternalID  string     `json:"external_id"`
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Client      *string    `json:"client"`
	Budget      *float64   `json:"budget"`
	BudgetType  *string    `json:"budget_type"`
	BudgetLabel string     `json:"budget_label"`
	Niche       *string    `json:"niche"`
	Score       *int       `json:"score"`
	Credibility *string    `json:"credibility"`
	Suspicious  *string    `json:"suspicious"`
	Status      string     `json:"status"`
	Reject      *string    `json:"reject_reason"`
	Rank        *int       `json:"rank"`
	ProjectID   *uuid.UUID `json:"project_id"`
	CreatedAt   time.Time  `json:"created_at"`
}

const leadCols = `id, source, external_id, url, title, description, client, budget::float8, budget_type, niche, score, credibility, suspicious,
	status, reject_reason, rank, project_id, created_at`

func scanLead(row pgx.Row) (*Lead, error) {
	l := &Lead{}
	var desc string
	err := row.Scan(&l.ID, &l.Source, &l.ExternalID, &l.URL, &l.Title, &desc, &l.Client, &l.Budget, &l.BudgetType, &l.Niche, &l.Score,
		&l.Credibility, &l.Suspicious, &l.Status, &l.Reject, &l.Rank, &l.ProjectID, &l.CreatedAt)
	if err != nil {
		return nil, err
	}
	l.Summary = Summary(desc)
	l.SourceLabel = SourceLabels[l.Source]
	bt := ""
	if l.BudgetType != nil {
		bt = *l.BudgetType
	}
	l.BudgetLabel = BudgetLabel(l.Budget, bt)
	return l, nil
}

func (s *Service) lead(ctx context.Context, id uuid.UUID) (*Lead, error) {
	return scanLead(s.DB.QueryRow(ctx, `SELECT `+leadCols+` FROM leads WHERE id = $1`, id))
}

// Inbox lists pasted Upwork jobs waiting for the next scan.
func (s *Service) Inbox(ctx context.Context) ([]Lead, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+leadCols+` FROM leads WHERE status = 'inbox' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Lead{}
	for rows.Next() {
		l, err := scanLead(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// ---- Scans ----

type Scan struct {
	ID             uuid.UUID       `json:"id"`
	Trigger        string          `json:"trigger"`
	Status         string          `json:"status"`
	Error          *string         `json:"error"`
	Decision       *string         `json:"decision"`
	OptionIndex    *int            `json:"option_index"`
	ProjectID      *uuid.UUID      `json:"project_id"`
	DecidedAt      *time.Time      `json:"decided_at"`
	CreatedAt      time.Time       `json:"created_at"`
	StartedAt      *time.Time      `json:"started_at"`
	FinishedAt     *time.Time      `json:"finished_at"`
	PresentedCount int             `json:"presented_count"`
	Report         json.RawMessage `json:"report,omitempty"`
}

const scanCols = `id, trigger, status, error, decision, option_index, project_id, decided_at, created_at, started_at, finished_at,
	COALESCE((report->>'option_count')::int, 0)`

func scanScan(row pgx.Row, withReport bool) (*Scan, error) {
	sc := &Scan{}
	dst := []any{&sc.ID, &sc.Trigger, &sc.Status, &sc.Error, &sc.Decision, &sc.OptionIndex, &sc.ProjectID, &sc.DecidedAt, &sc.CreatedAt,
		&sc.StartedAt, &sc.FinishedAt, &sc.PresentedCount}
	var rep []byte
	if withReport {
		dst = append(dst, &rep)
	}
	err := row.Scan(dst...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScanNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(rep) > 0 {
		sc.Report = rep
	}
	return sc, nil
}

// QueueScan asks the worker for a scan ("Quét ngay" or the schedule). Only one scan is active at a time.
func (s *Service) QueueScan(ctx context.Context, trigger string) (*Scan, error) {
	var id uuid.UUID
	err := s.DB.QueryRow(ctx, `INSERT INTO scan_runs (trigger) VALUES ($1) RETURNING id`, trigger).Scan(&id)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return nil, ErrScanRunning
	}
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func (s *Service) List(ctx context.Context) ([]Scan, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+scanCols+` FROM scan_runs ORDER BY created_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Scan{}
	for rows.Next() {
		sc, err := scanScan(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, *sc)
	}
	return out, rows.Err()
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Scan, error) {
	return scanScan(s.DB.QueryRow(ctx, `SELECT `+scanCols+`, report FROM scan_runs WHERE id = $1`, id), true)
}

// ---- Gate 1 decision ----

type DecisionInput struct {
	Action      string `json:"action"`
	OptionIndex *int   `json:"option_index"`
}

// Decide is the CEO's Gate 1 answer: select_option creates the project (D4-06), cancel skips this scan.
// Jobs presented in a skipped scan stay "presented" and are not shown again (BR-06).
func (s *Service) Decide(ctx context.Context, id uuid.UUID, in DecisionInput, who project.Actor) (*Scan, error) {
	if in.Action != "select_option" && in.Action != "cancel" {
		return nil, ErrInvalidAction
	}
	sc, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := openForDecision(sc); err != nil {
		return nil, err
	}
	var leadID uuid.UUID
	if in.Action == "select_option" {
		if in.OptionIndex == nil || *in.OptionIndex < 0 || *in.OptionIndex >= sc.PresentedCount {
			return nil, optionOutOfRange(sc.PresentedCount)
		}
		var src, ext string
		if err := s.DB.QueryRow(ctx, `SELECT id, source, external_id FROM leads WHERE scan_run_id = $1 AND rank = $2`, id, *in.OptionIndex+1).
			Scan(&leadID, &src, &ext); err != nil {
			return nil, err
		}
		// E6 is checked before the transaction: it may call the source API, which must not hold row locks.
		if open, err := s.stillOpen(ctx, src, ext); err == nil && !open {
			s.logf("lead closed", "scan_id", id, "source", src, "external_id", ext)
			return nil, ErrLeadClosed
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	locked, err := scanScan(tx.QueryRow(ctx, `SELECT `+scanCols+`, report FROM scan_runs WHERE id = $1 FOR UPDATE`, id), true)
	if err != nil {
		return nil, err
	}
	if err := openForDecision(locked); err != nil {
		return nil, err
	}
	var projectID *uuid.UUID
	if in.Action == "select_option" {
		var title, desc, src, ext string
		var client, niche *string
		var budget *float64
		var bt *string
		if err := tx.QueryRow(ctx, `SELECT title, description, client, niche, budget::float8, budget_type, source, external_id FROM leads WHERE id = $1 FOR UPDATE`, leadID).
			Scan(&title, &desc, &client, &niche, &budget, &bt, &src, &ext); err != nil {
			return nil, err
		}
		// ASCII fallback: the project code is built from the client name (YYYY-MM_Client).
		in2 := project.CreateInput{Client: map[string]string{"reddit": "Reddit client", "freelancer": "Freelancer client", "upwork": "Upwork client"}[src], Niche: deref(niche), Job: title}
		if c := strings.TrimSpace(strings.TrimPrefix(deref(client), "u/")); c != "" {
			in2.Client = c
		}
		if budget != nil && deref(bt) != "hour" { // an hourly rate is not a project budget
			in2.BudgetUSD = *budget
		}
		pid, err := project.CreateFromLead(ctx, tx, project.FromLead{CreateInput: in2, Report: locked.Report, OptionIndex: *in.OptionIndex,
			LeadRef: SourceLabels[src] + " · " + ext, ScanID: id}, who, s.now())
		if err != nil {
			return nil, err
		}
		projectID = &pid
		if _, err := tx.Exec(ctx, `UPDATE leads SET status = 'selected', project_id = $2 WHERE id = $1`, leadID, pid); err != nil {
			return nil, err
		}
	}
	var lead any
	if leadID != uuid.Nil {
		lead = leadID
	}
	var ip any
	if who.IP != "" && validIP(who.IP) {
		ip = who.IP
	}
	if _, err := tx.Exec(ctx, `UPDATE scan_runs SET decision = $2, option_index = $3, selected_lead_id = $4, project_id = $5, decided_by = $6,
		decided_ip = $7, decided_at = NOW() WHERE id = $1`, id, in.Action, in.OptionIndex, lead, projectID, who.UserID, ip); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.logf("gate 1 decided", "scan_id", id, "action", in.Action, "project_id", projectID)
	return s.Get(ctx, id)
}

func openForDecision(sc *Scan) error {
	if sc.Status != "presented" {
		return ErrGateNotOpen
	}
	if sc.DecidedAt != nil {
		return ErrAlreadyDecided
	}
	return nil
}

func (s *Service) stillOpen(ctx context.Context, source, ext string) (bool, error) {
	for _, src := range s.Sources {
		if src.Name() == source {
			if oc, ok := src.(OpenChecker); ok {
				return oc.StillOpen(ctx, ext)
			}
		}
	}
	return true, nil
}

func (s *Service) logf(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Info(msg, args...)
	}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
