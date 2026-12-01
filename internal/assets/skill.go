package assets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// state is kept in jobs.payload between the steps of one Skill 04 run.
type state struct {
	ChangeNote string       `json:"change_note,omitempty"`
	AgentJob   string       `json:"agent_job,omitempty"`
	Figma      *FigmaResult `json:"figma,omitempty"`
}

// FigmaResult: Exports resolved by the worker, or why there are none (E8, or the job is not UI Motion: BR-05).
type FigmaResult struct {
	Exports []FigmaExport `json:"exports"`
	Error   string        `json:"error,omitempty"`
}

// Result is what the agent reports for gather_assets (apps/desktop/src/core/gather.js).
type Result struct {
	Index struct {
		Roots     []string `json:"roots"`
		Files     int      `json:"files"`
		ScannedAt string   `json:"scanned_at"`
		AgeDays   float64  `json:"age_days"`
		Stale     bool     `json:"stale"`
		QueryMS   float64  `json:"query_ms"`
	} `json:"index"`
	Music []struct {
		Source     string  `json:"source"`
		Dest       string  `json:"dest"`
		BPM        *int    `json:"bpm"`
		Mood       string  `json:"mood"`
		BPMDiff    *int    `json:"bpm_diff"`
		MoodMatch  bool    `json:"mood_match"`
		Deviation  bool    `json:"deviation"`
		PreviewKey string  `json:"preview_key"`
		Duration   float64 `json:"duration_sec"`
	} `json:"music"`
	SFX []struct {
		Source   string `json:"source"`
		Dest     string `json:"dest"`
		Category string `json:"category"`
	} `json:"sfx"`
	Templates []struct {
		Source string `json:"source"`
		Dest   string `json:"dest"`
		Ext    string `json:"ext"`
	} `json:"templates"`
	AEScripts struct {
		Combo []struct {
			Name  string `json:"name"`
			Group string `json:"group"`
			Use   string `json:"use"`
		} `json:"combo"`
		Missing []struct {
			Name        string `json:"name"`
			Group       string `json:"group"`
			Alternative string `json:"alternative"`
		} `json:"missing"`
		Unapproved int `json:"unapproved"`
	} `json:"aescripts"`
	Figma []struct {
		Name string `json:"name"`
		Dest string `json:"dest"`
	} `json:"figma"`
	FigmaErrors []string `json:"figma_errors"`
	Design      []struct {
		Source   string `json:"source"`
		Dest     string `json:"dest"`
		Prepared bool   `json:"prepared"`
		Note     string `json:"note"`
	} `json:"design"`
	CopiedBytes  int64    `json:"copied_bytes"`
	MissingFiles []string `json:"missing_files"`
	AssetListKey string   `json:"asset_list_key"`
	Launched     []string `json:"launched"` // programs the agent started (D12-04: never AE, Blender, Premiere)
	Notes        []string `json:"notes"`
}

// Skill runs inside the worker's job transaction; Mode as in Skill 03 ("auto" simulates when no PC is paired).
type Skill struct{ Mode string }

func (s Skill) Run(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (any, []skills.Usage, error) {
	var st state
	_ = json.Unmarshal(in.Payload, &st)
	if st.AgentJob == "" {
		if s.Mode != "agent" {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_devices WHERE revoked_at IS NULL`).Scan(&n); err != nil {
				return nil, nil, err
			}
			if n == 0 {
				rep, u, err := skills.Run("skill_04", in)
				if err == nil {
					rep.Sections = append([]skills.Section{{Type: "notice", Title: "Báo cáo mô phỏng", Text: "Chưa ghép đôi máy dựng nên Skill 04 chưa tìm trong kho 4TB thật."}}, rep.Sections...)
				}
				return rep, u, err
			}
		}
		chosen, _, err := ChosenDirection(ctx, tx, projectID)
		if err != nil {
			return nil, nil, err
		}
		figmaLink := in.Specs["figma_url"]
		// BR-05: only UI Motion jobs with a link go through the Figma step (worker, outside the transaction).
		if in.Niche == "UI Motion" && st.Figma == nil {
			if figmaLink != "" {
				if err := save(ctx, tx, in.JobID, st); err != nil {
					return nil, nil, err
				}
				return nil, nil, &skills.Wait{Status: "ai", Msg: "Đang lấy frame Figma (máy chủ gọi Figma API, token không rời máy chủ)."}
			}
			st.Figma = &FigmaResult{Error: "chưa có link Figma (nhập ở bước khách đồng ý)"}
		}
		b := NewBrief(in.Niche, chosen)
		b.ChangeNote = in.ChangeNote
		if st.Figma != nil && st.Figma.Exports != nil {
			b.Figma = st.Figma.Exports
		}
		if in.Attempt > 1 { // "đổi tài nguyên": do not offer the same library files again
			ex, err := previousPicks(ctx, tx, projectID)
			if err != nil {
				return nil, nil, err
			}
			b.Exclude = append(b.Exclude, ex...)
		}
		input, _ := json.Marshal(map[string]any{"brief": b, "resume_job_id": in.JobID.String()})
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, project_id, input) VALUES ('gather_assets', $1, $2) RETURNING id::text`,
			projectID, input).Scan(&st.AgentJob); err != nil {
			return nil, nil, err
		}
		if err := save(ctx, tx, in.JobID, st); err != nil {
			return nil, nil, err
		}
		return nil, nil, &skills.Wait{Status: "waiting", Msg: fmt.Sprintf("Chờ máy dựng tìm trong kho 4TB: 3 bản nhạc %d BPM ± 5, mood %s, SFX, template, AEscripts. Kho chỉ đọc.",
			b.Music.BPM, b.Music.Mood)}
	}

	var status string
	var errText *string
	var raw, rawIn []byte
	if err := tx.QueryRow(ctx, `SELECT status, error, result, input FROM agent_jobs WHERE id = $1`, st.AgentJob).Scan(&status, &errText, &raw, &rawIn); err != nil {
		return nil, nil, err
	}
	switch status {
	case "queued", "running":
		return nil, nil, &skills.Wait{Status: "waiting"}
	case "failed", "blocked":
		msg := "Máy dựng không gom được tài nguyên"
		if errText != nil {
			msg += ": " + *errText
		}
		return nil, nil, &skills.StepError{Msg: msg + ". Sửa (cắm ổ 4TB, dọn chỗ trống...) rồi bấm Chạy lại."}
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, &skills.StepError{Msg: "Kết quả gom tài nguyên của máy dựng không đọc được."}
	}
	var job struct {
		Brief Brief `json:"brief"`
	}
	_ = json.Unmarshal(rawIn, &job)
	return BuildReport(in, job.Brief, res, st.Figma), nil, nil
}

func save(ctx context.Context, tx pgx.Tx, jobID uuid.UUID, st state) error {
	b, _ := json.Marshal(st)
	_, err := tx.Exec(ctx, `UPDATE jobs SET payload = $2 WHERE id = $1`, jobID, b)
	return err
}

// previousPicks lists the library files copied by earlier gather_assets runs of the project.
func previousPicks(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT x->>'source' FROM agent_jobs j,
		LATERAL jsonb_array_elements(COALESCE(j.result->'music','[]') || COALESCE(j.result->'sfx','[]') || COALESCE(j.result->'templates','[]')) x
		WHERE j.project_id = $1 AND j.kind = 'gather_assets' AND j.status = 'done'`, projectID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if len(out) > 500 {
		out = out[:500]
	}
	return out, err
}

func base(p string) string { return path.Base(strings.ReplaceAll(p, `\`, "/")) }

// BuildReport is the Gate 4 report (QT-05 §15 block).
func BuildReport(in skills.Input, b Brief, r Result, fig *FigmaResult) skills.Report {
	rep := skills.Report{Question: "Sếp đã nghe thử nhạc và duyệt danh sách asset/AEscripts này chưa để em cho máy chạy tự động dựng khung ạ?",
		ApproveLabel: "OK chạy tiếp"}
	sec := []skills.Section{{Type: "kv", Title: "Hướng đã chọn ở Gate 3", Rows: [][]string{{"Luồng", map[string]string{"speed_edit": "Speed-Edit", "master_craft": "Master-Craft"}[b.Flow]},
		{"Nhạc cần", fmt.Sprintf("%d BPM ± %d · mood %s", b.Music.BPM, b.Music.Tolerance, b.Music.Mood)}, {"Bộ phần mềm", b.Software}}}}
	sec = append(sec, skills.Section{Type: "kv", Title: "Kho 4TB (chỉ mục trên máy dựng)", Rows: [][]string{{"File trong chỉ mục", fmt.Sprint(r.Index.Files)},
		{"Quét lần cuối", fmt.Sprintf("%s (%.0f ngày trước)", r.Index.ScannedAt, r.Index.AgeDays)}, {"Thời gian truy vấn", fmt.Sprintf("%.0f ms", r.Index.QueryMS)},
		{"Dung lượng đã sao chép", fmt.Sprintf("%.1f MB", float64(r.CopiedBytes)/(1<<20))}}})
	if r.Index.Stale || len(r.MissingFiles) > 0 {
		t := "Chỉ mục cũ hơn 30 ngày (GD-02)."
		if len(r.MissingFiles) > 0 {
			t = fmt.Sprintf("%d file trong chỉ mục không còn trên ổ, đã bỏ qua và chọn file khác.", len(r.MissingFiles))
		}
		sec = append(sec, skills.Section{Type: "notice", Title: "Nên quét lại kho 4TB (E3)", Text: t + " Bấm \"Quét lại kho 4TB\" ở màn Máy dựng."})
	}
	if r.Index.QueryMS > 2000 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Truy vấn chậm (E10)", Text: fmt.Sprintf("Truy vấn mất %.0f ms, vượt 2 giây (BR-06). Nên quét lại để dựng lại chỉ mục.", r.Index.QueryMS)})
	}

	rows := [][]string{}
	dev := 0
	for i, m := range r.Music {
		bpm, diff := "chưa rõ", "—"
		if m.BPM != nil {
			bpm = fmt.Sprint(*m.BPM)
		}
		if m.BPMDiff != nil {
			diff = fmt.Sprintf("%+d BPM", *m.BPMDiff)
		}
		flag := "Khớp"
		if m.Deviation {
			dev++
			flag = "Lệch chuẩn: " + diff
			if !m.MoodMatch {
				flag += ", khác mood"
			}
		}
		mood := m.Mood
		if mood == "" {
			mood = "chưa rõ"
		}
		rows = append(rows, []string{fmt.Sprint(i + 1), base(m.Dest), bpm, mood, flag})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "Nhạc (02_assets/music)", Cols: []string{"#", "File", "BPM", "Mood", "Lệch chuẩn?"}, Rows: rows})
	if len(r.Music) < b.Music.Count || dev > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Không đủ nhạc khớp (E4)", Text: fmt.Sprintf("Có %d/%d bản khớp %d BPM ± %d và mood %s. Bản lệch chuẩn được đánh dấu ở bảng trên.",
			len(r.Music)-dev, b.Music.Count, b.Music.BPM, b.Music.Tolerance, b.Music.Mood)})
	}
	for i, m := range r.Music {
		if m.PreviewKey != "" {
			sec = append(sec, skills.Section{Type: "audio", Title: fmt.Sprintf("Nghe thử %d: %s", i+1, base(m.Dest)), Key: m.PreviewKey, Text: "Đoạn 30 giây, MP3 chất lượng thấp. File gốc ở máy dựng."})
		}
	}
	rows = [][]string{}
	for _, x := range r.SFX {
		rows = append(rows, []string{x.Category, base(x.Dest)})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "SFX (02_assets/sfx)", Cols: []string{"Loại", "File"}, Rows: rows})
	rows = [][]string{}
	for _, x := range r.Templates {
		rows = append(rows, []string{base(x.Dest), x.Ext, x.Source})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "Template (02_assets/templates)", Cols: []string{"File", "Loại", "Nguồn trong kho"}, Rows: rows})

	switch {
	case len(r.Figma) > 0:
		rows = [][]string{}
		for _, f := range r.Figma {
			rows = append(rows, []string{f.Name, base(f.Dest)})
		}
		sec = append(sec, skills.Section{Type: "table", Title: "Figma (02_assets/figma)", Cols: []string{"Frame", "File"}, Rows: rows})
	case in.Niche != "UI Motion":
		sec = append(sec, skills.Section{Type: "text", Title: "Figma", Text: "Không xuất: job không thuộc ngách UI Motion (BR-05)."})
	}
	var ferr []string
	if fig != nil && fig.Error != "" {
		ferr = append(ferr, fig.Error)
	}
	ferr = append(ferr, r.FigmaErrors...)
	if len(ferr) > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Chưa xuất được Figma (E8)", Text: strings.Join(ferr, " · ")})
	}

	rows = [][]string{}
	for _, d := range r.Design {
		st := "Đã đặt layer chờ thay"
		if !d.Prepared {
			st = d.Note
		}
		rows = append(rows, []string{base(d.Dest), st})
	}
	if len(rows) > 0 {
		sec = append(sec, skills.Section{Type: "table", Title: "Ps / Ai (bản sao template cho thumbnail)", Cols: []string{"File", "Trạng thái"}, Rows: rows})
	}

	rows = [][]string{}
	for _, c := range r.AEScripts.Combo {
		rows = append(rows, []string{c.Name, c.Group, c.Use})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "Combo AEscripts (chỉ script đã cài, BR-04)", Cols: []string{"Script", "Nhóm", "Dùng cho cảnh"}, Rows: rows})
	if len(r.AEScripts.Missing) > 0 {
		var t []string
		for _, m := range r.AEScripts.Missing {
			x := fmt.Sprintf("%s (%s) chưa cài, không có trong combo", m.Name, m.Group)
			if m.Alternative != "" {
				x += ", thay bằng " + m.Alternative
			} else {
				x += ", không có script cùng nhóm đã cài"
			}
			t = append(t, x)
		}
		sec = append(sec, skills.Section{Type: "notice", Title: "AEscripts chưa cài (E5)", Text: strings.Join(t, ". ") + "."})
	}
	if r.AEScripts.Unapproved > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Bảng tên → nhóm chưa duyệt", Text: fmt.Sprintf("%d script trên máy dựng chưa được duyệt nhóm nên chưa dùng. Duyệt trong app Máy dựng.", r.AEScripts.Unapproved)})
	}
	launched := "chỉ FFmpeg"
	if len(r.Launched) > 0 {
		launched = strings.Join(r.Launched, ", ")
	}
	sec = append(sec, skills.Section{Type: "text", Title: "Danh sách tài nguyên", Text: fmt.Sprintf("02_assets/asset_list.md (đường dẫn, BPM, mood, nguồn). Máy dựng đã chạy: %s. After Effects, Blender, Premiere chưa mở và sẽ không mở trước khi sếp duyệt (BR-07).", launched),
		Key: r.AssetListKey})
	for _, n := range r.Notes {
		sec = append(sec, skills.Section{Type: "notice", Title: "Ghi chú của máy dựng", Text: n})
	}
	rep.Sections = sec
	return skills.Decorate(rep, in)
}

// FigmaRunner is the worker step for Skill 04 jobs in status "ai": resolve the Figma link into image URLs with the
// server token (outside any transaction), then put the job back in the queue. An error is kept and shown as E8.
type FigmaRunner struct {
	DB  *pgxpool.Pool
	Fig Exporter // nil = no FIGMA_TOKEN
	Log *slog.Logger
}

func (r FigmaRunner) Recover(ctx context.Context) error {
	_, err := r.DB.Exec(ctx, `UPDATE jobs SET status = 'ai' WHERE status = 'running' AND kind = 'skill_04' AND payload ? 'figma_step'`)
	return err
}

func (r FigmaRunner) RunNext(ctx context.Context) (bool, error) {
	var jobID uuid.UUID
	var payload []byte
	var link *string
	err := r.DB.QueryRow(ctx, `UPDATE jobs j SET status = 'running', payload = j.payload || '{"figma_step":true}' WHERE j.id = (SELECT id FROM jobs WHERE status = 'ai' AND kind = 'skill_04'
		ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING j.id, j.payload, (SELECT client_specs->>'figma_url' FROM projects p WHERE p.id = j.project_id)`).Scan(&jobID, &payload, &link)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var st state
	_ = json.Unmarshal(payload, &st)
	res := &FigmaResult{}
	switch {
	case r.Fig == nil:
		res.Error = ErrNoFigmaToken.Error()
	case link == nil || *link == "":
		res.Error = "chưa có link Figma"
	default:
		res.Exports, err = r.Fig.Export(ctx, *link)
		if err != nil {
			res.Error = err.Error()
		}
	}
	st.Figma = res
	b, _ := json.Marshal(st)
	if _, err := r.DB.Exec(ctx, `UPDATE jobs SET status = 'queued', payload = $2 WHERE id = $1 AND status = 'running'`, jobID, b); err != nil {
		return true, err
	}
	if r.Log != nil {
		r.Log.Info("skill_04 figma step", "job_id", jobID, "exports", len(res.Exports), "error", res.Error)
	}
	return true, nil
}

func (r FigmaRunner) Drain(ctx context.Context) (int, error) {
	n := 0
	for {
		ok, err := r.RunNext(ctx)
		if err != nil || !ok {
			return n, err
		}
		n++
	}
}
