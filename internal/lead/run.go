package lead

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func validIP(s string) bool { return net.ParseIP(s) != nil }

// firstScanWindow is how far back the very first scan reads (no earlier scan to start from).
const firstScanWindow = 7 * 24 * time.Hour

// RecoverStale fails scans left "running" by a worker that stopped mid-scan, so the next scan can start.
func (s *Service) RecoverStale(ctx context.Context) error {
	_, err := s.DB.Exec(ctx, `UPDATE scan_runs SET status = 'failed', error = 'worker dừng giữa lần quét', finished_at = NOW() WHERE status = 'running'`)
	return err
}

// RunNext claims the queued scan, if any, and runs it. It returns false when nothing was queued.
func (s *Service) RunNext(ctx context.Context) (bool, error) {
	var id uuid.UUID
	err := s.DB.QueryRow(ctx, `UPDATE scan_runs SET status = 'running', started_at = clock_timestamp()
		WHERE id = (SELECT id FROM scan_runs WHERE status = 'queued' ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING id`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := s.run(ctx, id); err != nil {
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		_, _ = s.DB.Exec(context.WithoutCancel(ctx), `UPDATE scan_runs SET status = 'failed', error = $2, finished_at = clock_timestamp() WHERE id = $1`, id, msg)
		return true, err
	}
	return true, nil
}

type sourceResult struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	OK    bool   `json:"ok"`
	Count int    `json:"count"`
	Error string `json:"error,omitempty"`
}

type inboxRow struct {
	id  uuid.UUID
	raw Raw
}

func (s *Service) run(ctx context.Context, id uuid.UUID) error {
	var since time.Time
	err := s.DB.QueryRow(ctx, `SELECT started_at FROM scan_runs WHERE status = 'presented' ORDER BY started_at DESC LIMIT 1`).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		since = s.now().Add(-firstScanWindow)
	} else if err != nil {
		return err
	}
	// E5: a broken source is skipped and reported; the others still run.
	var raws []Raw
	results := []sourceResult{}
	for _, src := range s.Sources {
		got, err := src.Fetch(ctx, since)
		r := sourceResult{Name: src.Name(), Label: SourceLabels[src.Name()], OK: err == nil, Count: len(got)}
		if err != nil {
			r.Error = err.Error()
			s.logf("lead source failed", "scan_id", id, "source", src.Name(), "error", err)
		}
		results = append(results, r)
		raws = append(raws, got...)
	}
	fetched := len(raws)
	inbox, err := s.inboxRows(ctx)
	if err != nil {
		return err
	}
	results = append(results, sourceResult{Name: "upwork", Label: SourceLabels["upwork"], OK: true, Count: len(inbox)})
	for _, in := range inbox {
		raws = append(raws, in.raw)
	}
	seen, err := s.seenFunc(ctx, raws, inbox)
	if err != nil {
		return err
	}
	sc := s.scorer()
	out, err := Evaluate(ctx, raws, seen, sc)
	if err != nil {
		return fmt.Errorf("scorer %s: %w", sc.Name(), err)
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	presented := Presented(out)
	for i, o := range out {
		status := "rejected"
		if o.Rank > 0 {
			status = "presented"
		}
		var leadID uuid.UUID
		if i >= fetched { // pasted Upwork job: the row exists, it leaves the inbox now
			leadID = inbox[i-fetched].id
			if _, err := tx.Exec(ctx, `UPDATE leads SET scan_run_id = $2, status = $3 WHERE id = $1`, leadID, id, status); err != nil {
				return err
			}
		} else {
			if leadID, err = insertLead(ctx, tx, o.Raw, &id, status, o.Fingerprint); err != nil {
				return err
			}
			if leadID == uuid.Nil { // already stored by an earlier scan: nothing to update
				continue
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE leads SET niche = NULLIF($2,''), score = $3, credibility = NULLIF($4,''), suspicious = NULLIF($5,''),
			reject_reason = NULLIF($6,''), rank = NULLIF($7,0) WHERE id = $1`,
			leadID, o.Niche, scoreOrNil(o), o.Credibility, o.Suspicious, o.Reject, o.Rank); err != nil {
			return err
		}
	}
	rep := buildReport(presented, Counts(out), results, sc.Name())
	b, _ := json.Marshal(rep)
	if _, err := tx.Exec(ctx, `UPDATE scan_runs SET status = 'presented', report = $2, finished_at = clock_timestamp() WHERE id = $1`, id, b); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.logf("scan presented", "scan_id", id, "fetched", fetched, "inbox", len(inbox), "presented", len(presented))
	return nil
}

func scoreOrNil(o Outcome) any {
	if o.Niche == "" {
		return nil
	}
	return o.Score
}

func (s *Service) inboxRows(ctx context.Context) ([]inboxRow, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, raw FROM leads WHERE status = 'inbox' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []inboxRow{}
	for rows.Next() {
		var r inboxRow
		var b []byte
		if err := rows.Scan(&r.id, &b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &r.raw); err != nil {
			continue // E8: an unreadable pasted job is skipped
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// seenFunc preloads which jobs earlier scans already stored (by source id, or by title on another source).
func (s *Service) seenFunc(ctx context.Context, raws []Raw, inbox []inboxRow) (func(Raw, string) bool, error) {
	srcs, exts, fps := []string{}, []string{}, []string{}
	for _, r := range raws {
		srcs, exts, fps = append(srcs, r.Source), append(exts, r.ExternalID), append(fps, Fingerprint(r.Title))
	}
	inInbox := map[string]bool{}
	for _, in := range inbox {
		inInbox[in.raw.Source+"\x00"+in.raw.ExternalID] = true
	}
	keys := map[string]bool{}
	byFP := map[string][]string{}
	rows, err := s.DB.Query(ctx, `SELECT source, external_id, fingerprint FROM leads
		WHERE status <> 'inbox' AND ((source, external_id) IN (SELECT * FROM unnest($1::text[], $2::text[])) OR fingerprint = ANY($3))`, srcs, exts, fps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var src, ext, fp string
		if err := rows.Scan(&src, &ext, &fp); err != nil {
			return nil, err
		}
		keys[src+"\x00"+ext] = true
		byFP[fp] = append(byFP[fp], src+"\x00"+ext)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return func(r Raw, fp string) bool {
		k := r.Source + "\x00" + r.ExternalID
		if keys[k] && !inInbox[k] {
			return true
		}
		for _, other := range byFP[fp] {
			if other != k && fp != "" {
				return true
			}
		}
		return false
	}, nil
}

// Report keeps the shape of every Gate report (skills.Report: question, sections, option_count) so the web
// renders it like the other Gates, plus structured fields for the Gate 1 screen.
type Report struct {
	Question     string           `json:"question"`
	ApproveLabel string           `json:"approve_label"`
	OptionCount  int              `json:"option_count"`
	Sections     []map[string]any `json:"sections"`
	Leads        []ReportLead     `json:"leads"`
	Rejected     map[string]int   `json:"rejected"`
	Sources      []sourceResult   `json:"sources"`
	Scorer       string           `json:"scorer"`
	Suspicious   string           `json:"suspicious,omitempty"`
}

type ReportLead struct {
	Rank        int      `json:"rank"`
	Source      string   `json:"source"`
	SourceLabel string   `json:"source_label"`
	ExternalID  string   `json:"external_id"`
	URL         string   `json:"url"`
	Title       string   `json:"title"`
	Client      string   `json:"client,omitempty"`
	Niche       string   `json:"niche"`
	Budget      *float64 `json:"budget"`
	BudgetType  string   `json:"budget_type,omitempty"`
	BudgetLabel string   `json:"budget_label"`
	Score       int      `json:"score"`
	Credibility string   `json:"credibility"`
	Summary     string   `json:"summary"`
	Suspicious  string   `json:"suspicious,omitempty"`
	Reason      string   `json:"reason"`
	Deadline    string   `json:"deadline,omitempty"`
}

func buildReport(presented []Outcome, counts map[string]int, sources []sourceResult, scorer string) Report {
	rep := Report{
		Question:     "Sếp duyệt chọn kèo nào trong danh sách trên để em cho Skill 02 tiến hành phân tích và lập báo giá chi tiết ạ?",
		ApproveLabel: "Chọn kèo", OptionCount: len(presented), Rejected: counts, Sources: sources, Scorer: scorer, Leads: []ReportLead{},
	}
	var errs []string
	for _, s := range sources {
		if !s.OK {
			errs = append(errs, fmt.Sprintf("%s lỗi (%s)", s.Label, s.Error))
		}
	}
	if len(errs) > 0 {
		rep.Sections = append(rep.Sections, map[string]any{"type": "notice", "title": "Nguồn lỗi (E5)", "text": "Nguồn lỗi: " + strings.Join(errs, "; ") + ". Các nguồn còn lại vẫn được quét."})
	}
	var flagged []string
	rows := [][]string{}
	opts := []map[string]any{}
	for _, o := range presented {
		l := ReportLead{Rank: o.Rank, Source: o.Source, SourceLabel: SourceLabels[o.Source], ExternalID: o.ExternalID, URL: o.URL, Title: o.Title,
			Client: o.Client, Niche: o.Niche, Budget: o.Budget, BudgetType: o.BudgetType, BudgetLabel: BudgetLabel(o.Budget, o.BudgetType),
			Score: o.Score, Credibility: o.Credibility, Summary: Summary(o.Description), Suspicious: o.Suspicious, Reason: o.Reason, Deadline: o.Deadline}
		rep.Leads = append(rep.Leads, l)
		rows = append(rows, []string{fmt.Sprint(l.Rank), l.SourceLabel, l.Title, l.Niche, l.BudgetLabel, fmt.Sprint(l.Score), l.Credibility, l.Summary})
		lines := []string{fmt.Sprintf("%s · %s · %s", l.SourceLabel, l.Niche, l.BudgetLabel), fmt.Sprintf("Điểm %d · Uy tín: %s", l.Score, l.Credibility)}
		if l.Summary != "" {
			lines = append(lines, l.Summary)
		}
		if l.Suspicious != "" {
			lines = append(lines, "Nghi ngờ (E1): mô tả có câu ra lệnh cho AI, đã bỏ qua: \""+l.Suspicious+"\"")
			flagged = append(flagged, fmt.Sprintf("kèo %d", l.Rank))
		}
		opts = append(opts, map[string]any{"title": fmt.Sprintf("%d. %s", l.Rank, l.Title), "lines": lines})
	}
	if len(flagged) > 0 {
		rep.Suspicious = "Mô tả của " + strings.Join(flagged, ", ") + " có câu ra lệnh cho AI. Hệ thống coi đó là dữ liệu, không làm theo, không gửi gì cho ai."
		rep.Sections = append(rep.Sections, map[string]any{"type": "notice", "title": "Cảnh báo nội dung (E1)", "text": rep.Suspicious})
	}
	if len(presented) == 0 {
		rep.Sections = append(rep.Sections, map[string]any{"type": "text", "title": "Kết quả", "text": "Lần quét này không có kèo đạt chuẩn. " + countsLine(counts) + "."})
	} else {
		rep.Sections = append(rep.Sections,
			map[string]any{"type": "table", "title": "Top job lần quét này", "cols": []string{"#", "Nguồn", "Job", "Ngách", "Ngân sách", "Điểm", "Uy tín", "Tóm tắt yêu cầu"}, "rows": rows},
			map[string]any{"type": "options", "title": "Chọn kèo", "options": opts})
	}
	srcLine := []string{}
	for _, s := range sources {
		if s.OK {
			srcLine = append(srcLine, fmt.Sprintf("%s: %d job", s.Label, s.Count))
		}
	}
	rep.Sections = append(rep.Sections, map[string]any{"type": "text", "title": "Tóm tắt lần quét", "text": strings.Join(srcLine, " · ") + ". " + countsLine(counts) + "."})
	return rep
}
