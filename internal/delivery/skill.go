package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

const DemoSec = 15 // BR-03

type state struct {
	AgentJob string `json:"agent_job,omitempty"`
}

// Check is one QC line (BR-01: always the 3 checks; plus the file specs).
type Check struct {
	Item      string   `json:"item"` // specs | black | audio
	OK        bool     `json:"ok"`
	Detail    string   `json:"detail"`
	Timecodes []string `json:"timecodes"`
}

// Result is what the agent reports for qc_master (apps/desktop/src/core/qc.js).
type Result struct {
	Master struct {
		Path         string  `json:"path"`
		Name         string  `json:"name"`
		SHA256Before string  `json:"sha256_before"`
		SHA256After  string  `json:"sha256_after"`
		Width        int     `json:"width"`
		Height       int     `json:"height"`
		Ratio        string  `json:"ratio"`
		FPS          float64 `json:"fps"`
		DurationSec  float64 `json:"duration_sec"`
	} `json:"master"`
	Others     []string    `json:"other_masters"` // GD-01: older files in 04_exports, not checked
	Checks     []Check     `json:"checks"`
	Highlights []Highlight `json:"highlights"`
	Demo       struct {
		Path      string  `json:"path"`
		Key       string  `json:"key"`
		StartSec  float64 `json:"start_sec"`
		Duration  float64 `json:"duration_sec"`
		Subtitled string  `json:"subtitles"` // srt | title
	} `json:"demo"`
	QCReportKey string   `json:"qc_report_key"`
	Notes       []string `json:"notes"`
}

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
				rep, u, err := skills.Run("skill_06", in)
				if err == nil {
					rep.Sections = append([]skills.Section{{Type: "notice", Title: "Báo cáo mô phỏng", Text: "Chưa ghép đôi máy dựng nên Skill 06 chưa kiểm bản Master thật."}}, rep.Sections...)
				}
				return rep, u, err
			}
		}
		input, _ := json.Marshal(map[string]any{"qc": map[string]any{"ratio": in.Specs["ratio"], "resolution": in.Specs["resolution"], "title": in.Client,
			"demo_sec": DemoSec, "black_min_sec": 0.1, "clip_dbfs": 0}, "resume_job_id": in.JobID.String()})
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, project_id, input) VALUES ('qc_master', $1, $2) RETURNING id::text`, projectID, input).Scan(&st.AgentJob); err != nil {
			return nil, nil, err
		}
		b, _ := json.Marshal(st)
		if _, err := tx.Exec(ctx, `UPDATE jobs SET payload = $2 WHERE id = $1`, in.JobID, b); err != nil {
			return nil, nil, err
		}
		return nil, nil, &skills.Wait{Status: "waiting", Msg: "Chờ máy dựng tìm bản Master trong 04_exports và kiểm QC (khung đen, tỷ lệ, âm thanh), cắt clip demo 15 giây. Master chỉ đọc."}
	}
	var status string
	var errText *string
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT status, error, result FROM agent_jobs WHERE id = $1`, st.AgentJob).Scan(&status, &errText, &raw); err != nil {
		return nil, nil, err
	}
	switch status {
	case "queued", "running":
		return nil, nil, &skills.Wait{Status: "waiting"}
	case "failed", "blocked":
		msg := "Máy dựng không kiểm được bản Master"
		if errText != nil {
			msg = *errText
		}
		return nil, nil, &skills.StepError{Msg: msg + ". Xuất bản Master vào 04_exports rồi bấm Chạy lại."}
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, &skills.StepError{Msg: "Kết quả QC của máy dựng không đọc được."}
	}
	var free *int
	var fee *float64
	err := tx.QueryRow(ctx, `SELECT rc.free_revisions, rc.revision_fee::float8 FROM proposals pr JOIN rate_cards rc ON rc.id = pr.rate_card_id
		WHERE pr.project_id = $1 AND pr.finalized_at IS NOT NULL ORDER BY pr.attempt DESC LIMIT 1`, projectID).Scan(&free, &fee)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}
	d := drafts(draftIn{Client: in.Client, Job: in.Job, Niche: in.Niche, Package: in.Package, Lang: in.Specs["language"], Master: res.Master.Name,
		Resolution: fmt.Sprintf("%dx%d", res.Master.Width, res.Master.Height), DurationSec: res.Master.DurationSec, Highlights: res.Highlights,
		FreeRevisions: free, RevisionFee: fee, FollowUpOn: time.Now().Add(48 * time.Hour)})
	return BuildReport(in, res, d, time.Now()), nil, nil
}

var checkLabel = map[string]string{"specs": "Độ phân giải / tỷ lệ so với yêu cầu khách", "black": "Khung hình đen", "audio": "Âm thanh vỡ (đỉnh chạm 0 dBFS)"}

// BuildReport is the Gate 6 report (QT-07 §15). Data carries the drafts so the decision can save the final texts.
func BuildReport(in skills.Input, r Result, d map[string]string, now time.Time) skills.Report {
	rep := skills.Report{Question: "Sếp duyệt nội dung giao hàng và bài đăng Social này để hoàn tất dự án chưa ạ? Hệ thống không gửi gì: sếp tự gửi khách và tự đăng bài.",
		ApproveLabel: "Duyệt bàn giao"}
	rows := [][]string{}
	failed := []string{}
	for _, c := range r.Checks {
		res := "Đạt"
		if !c.OK {
			res = "Không đạt"
			failed = append(failed, checkLabel[c.Item])
		}
		if c.Detail != "" {
			res += ": " + c.Detail
		}
		rows = append(rows, []string{checkLabel[c.Item], res, strings.Join(c.Timecodes, ", ")})
	}
	m := r.Master
	sec := []skills.Section{
		{Type: "kv", Title: "Bản Master", Rows: [][]string{{"File", "04_exports/" + m.Name}, {"Thông số", fmt.Sprintf("%dx%d (%s), %.2f fps, %s", m.Width, m.Height, m.Ratio, m.FPS, tc(m.DurationSec))},
			{"sha256", short(m.SHA256Before) + map[bool]string{true: " · không đổi sau QC", false: " · ĐÃ THAY ĐỔI trong lúc QC"}[m.SHA256Before == m.SHA256After]}}},
		{Type: "table", Title: "QC", Cols: []string{"Mục", "Kết quả", "Timecode"}, Rows: rows},
	}
	if len(failed) > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "QC không đạt (E4/E5)", Text: "Không đạt: " + strings.Join(failed, ", ") + ". Em vẫn soạn nháp (GD-02); sếp nên sửa Master trước khi gửi khách rồi bấm Yêu cầu sửa để kiểm lại."})
	}
	if len(r.Others) > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Nhiều file trong 04_exports (GD-01)", Text: "Đã kiểm file mới nhất " + m.Name + ". Bỏ qua: " + strings.Join(r.Others, ", ") + "."})
	}
	if r.Demo.Key != "" {
		t := fmt.Sprintf("File mới 04_exports/%s, %.0f giây từ %s, phụ đề %s. Master không bị sửa (BR-02).", path.Base(strings.ReplaceAll(r.Demo.Path, `\`, "/")), r.Demo.Duration, tc(r.Demo.StartSec),
			map[string]string{"srt": "theo lời thoại", "title": "tiêu đề dự án (Master không có phụ đề)"}[r.Demo.Subtitled])
		if r.Demo.Duration < DemoSec-0.5 {
			t += " Video ngắn hơn 15 giây nên dùng cả video (E6)."
		}
		sec = append(sec, skills.Section{Type: "video", Title: "Clip demo 15 giây", Key: r.Demo.Key, Text: t})
	}
	follow := now.Add(48 * time.Hour)
	sec = append(sec,
		skills.Section{Type: "draft", Key: "delivery", Title: "Nháp tin bàn giao (sếp tự gửi)", Text: d["delivery"]},
		skills.Section{Type: "draft", Key: "followup", Title: fmt.Sprintf("Nháp follow-up 48 giờ (gửi khoảng %s; sẽ hiện ở \"Cần làm hôm nay\")", follow.In(vnTZ).Format("15:04 02/01")), Text: d["followup"]},
		skills.Section{Type: "notice", Title: "Caption chưa được phép đăng (E7)", Text: "Chưa biết khách có cho đăng case study không (QT-07 Q-01). Sếp xin phép khách trước khi đăng."},
		skills.Section{Type: "draft", Key: "linkedin", Title: "Caption LinkedIn", Text: d["linkedin"]},
		skills.Section{Type: "draft", Key: "facebook", Title: "Caption Facebook", Text: d["facebook"]},
		skills.Section{Type: "draft", Key: "x", Title: "Caption X", Text: d["x"]},
	)
	if r.QCReportKey != "" {
		sec = append(sec, skills.Section{Type: "text", Title: "Báo cáo QC", Text: "05_delivery/qc_report.md trên máy dựng.", Key: r.QCReportKey})
	}
	for _, n := range r.Notes {
		sec = append(sec, skills.Section{Type: "notice", Title: "Ghi chú của máy dựng", Text: n})
	}
	rep.Sections = sec
	rep.Data, _ = json.Marshal(map[string]any{"drafts": d, "master": m.Name, "master_sha256": m.SHA256After})
	return skills.Decorate(rep, in)
}

var vnTZ = time.FixedZone("ICT", 7*3600)

func short(s string) string {
	if len(s) > 12 {
		return s[:12] + "…"
	}
	return s
}
