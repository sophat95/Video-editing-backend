package direction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// state is what Skill 03 keeps in jobs.payload between its steps.
type state struct {
	ChangeNote string    `json:"change_note,omitempty"`
	AgentJob   string    `json:"agent_job,omitempty"`
	AI         *AIResult `json:"ai,omitempty"`
}

// AIResult is what the worker's AI step adds (Whisper + Vision, run outside the job transaction).
type AIResult struct {
	Transcripts []Transcript `json:"transcripts"`
	NoSpeech    bool         `json:"no_speech"`
	Vision      string       `json:"vision"`
	Errors      []string     `json:"errors"`
	Simulated   bool         `json:"simulated"`
}

type Transcript struct {
	Source  string `json:"source"`
	Key     string `json:"key"`
	Cues    int    `json:"cues"`
	Preview string `json:"preview"`
}

// Skill runs inside the worker's job transaction. Mode: "agent" = always use the editing-PC agent (production);
// "auto" = use it when a device is paired, otherwise present a simulated report (development, tests).
type Skill struct {
	Mode      string
	MaxFrames int // Q-03: frames sent to Vision; 9 by default
}

func (s Skill) maxFrames() int {
	if s.MaxFrames <= 0 {
		return 9
	}
	return s.MaxFrames
}

func (s Skill) Run(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (any, []skills.Usage, error) {
	var st state
	_ = json.Unmarshal(in.Payload, &st)
	if st.AgentJob == "" {
		if s.Mode != "agent" {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_devices WHERE revoked_at IS NULL`).Scan(&n); err != nil {
				return nil, nil, err
			}
			if n == 0 { // development without an editing PC: say clearly that this report is simulated
				rep, u, err := skills.Run("skill_03", in)
				if err == nil {
					rep.Sections = append([]skills.Section{{Type: "notice", Title: "Báo cáo mô phỏng", Text: "Chưa ghép đôi máy dựng nên Skill 03 chưa phân tích video thật. Ghép đôi ở màn Máy dựng rồi yêu cầu sửa để chạy lại."}}, rep.Sections...)
				}
				return rep, u, err
			}
		}
		// Reuse an analysis of the same files (request changes at Gate 3 only redoes steps 8-12).
		var reuse string
		err := tx.QueryRow(ctx, `SELECT id::text FROM agent_jobs WHERE project_id = $1 AND kind = 'analyze_reference' AND status = 'done'
			AND input->>'footage_path' = $2 AND COALESCE(input->>'reference_path', '') = $3 ORDER BY finished_at DESC LIMIT 1`,
			projectID, in.FootagePath, in.ReferencePath).Scan(&reuse)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, err
		}
		if reuse != "" {
			st.AgentJob = reuse
			if err := save(ctx, tx, in.JobID, st); err != nil {
				return nil, nil, err
			}
			return nil, nil, &skills.Wait{Status: "ai", Msg: "Dùng lại phân tích video mẫu đã có, chạy lại bước AI và lập hướng."}
		}
		if in.FootagePath == "" {
			return nil, nil, &skills.StepError{Msg: "Chưa có đường dẫn footage (khách đồng ý cần footage)."}
		}
		input, _ := json.Marshal(map[string]any{"footage_path": in.FootagePath, "reference_path": in.ReferencePath, "resume_job_id": in.JobID.String(),
			"max_frames": s.maxFrames(), "scene_threshold": 0.3})
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, project_id, input) VALUES ('analyze_reference', $1, $2) RETURNING id::text`,
			projectID, input).Scan(&st.AgentJob); err != nil {
			return nil, nil, err
		}
		if err := save(ctx, tx, in.JobID, st); err != nil {
			return nil, nil, err
		}
		msg := "Chờ máy dựng phân tích video mẫu và footage (FFmpeg: nhịp cắt, khung hình, âm thanh). Footage chỉ đọc."
		if in.ReferencePath == "" {
			msg += " Không có video mẫu (E7)."
		}
		return nil, nil, &skills.Wait{Status: "waiting", Msg: msg}
	}

	var status string
	var errText *string
	var raw []byte
	var device *string
	if err := tx.QueryRow(ctx, `SELECT j.status, j.error, j.result, d.name FROM agent_jobs j LEFT JOIN agent_devices d ON d.id = j.taken_by WHERE j.id = $1`,
		st.AgentJob).Scan(&status, &errText, &raw, &device); err != nil {
		return nil, nil, err
	}
	switch status {
	case "queued", "running":
		return nil, nil, &skills.Wait{Status: "waiting"}
	case "failed", "blocked":
		msg := "Máy dựng không phân tích được"
		if errText != nil {
			msg += ": " + *errText
		}
		return nil, nil, &skills.StepError{Msg: msg + ". Sửa đường dẫn hoặc file rồi bấm Chạy lại."}
	}
	if st.AI == nil {
		return nil, nil, &skills.Wait{Status: "ai", Msg: "Máy dựng phân tích xong. Đang bóc băng (Whisper) và phân tích hình (Vision) trên máy chủ."}
	}
	var an Analysis
	if err := json.Unmarshal(raw, &an); err != nil {
		return nil, nil, &skills.StepError{Msg: "Kết quả phân tích của máy dựng không đọc được."}
	}
	pbs, err := ListPlaybooks(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	dev := "máy dựng"
	if device != nil {
		dev = *device
	}
	return buildReport(in, an, *st.AI, Match(pbs, an.Reference, in.Niche), dev), nil, nil
}

func save(ctx context.Context, tx pgx.Tx, jobID uuid.UUID, st state) error {
	b, _ := json.Marshal(st)
	_, err := tx.Exec(ctx, `UPDATE jobs SET payload = $2 WHERE id = $1`, jobID, b)
	return err
}

func buildReport(in skills.Input, an Analysis, ai AIResult, picks []Pick, device string) skills.Report {
	rep := skills.Report{
		Question:     "Sếp duyệt chọn Phương án Đạo diễn nào hay muốn thay đổi định hướng thẩm mỹ trước khi em tiến hành gom tài nguyên ổ 4TB ạ?",
		ApproveLabel: "Duyệt phương án",
		OptionCount:  2,
	}
	rows := [][]string{}
	if an.Reference != nil {
		r := an.Reference
		rows = append(rows, []string{"Video mẫu", r.Path}, []string{"Thời lượng", fmt.Sprintf("%.1f giây", r.DurationSec)},
			[]string{"Số cú cắt", fmt.Sprint(r.Cuts)}, []string{"Nhịp cắt", fmt.Sprintf("%.1f cắt/phút", r.CutsPerMin)},
			[]string{"Độ dài cảnh TB", fmt.Sprintf("%.1f giây", r.AvgShotSec)})
	} else {
		rows = append(rows, []string{"Video mẫu", "Không có video mẫu (E7): lập hướng từ yêu cầu job và playbook"})
	}
	footage := fmt.Sprintf("%d file, %d file có tiếng", an.Footage.Files, an.Footage.WithAudio)
	if an.Footage.Unchanged {
		footage += ", không file nào bị đổi (chỉ đọc, BR-05)"
	} else {
		footage += ", CẢNH BÁO: footage thay đổi trong lúc phân tích"
	}
	rows = append(rows, []string{"Footage", footage}, []string{"Phân tích trên", device})
	sec := []skills.Section{{Type: "kv", Title: "Phân tích video mẫu", Rows: rows}}
	if an.Moodboard != "" {
		sec = append(sec, skills.Section{Type: "image", Title: "Moodboard (khung hình tiêu biểu của video mẫu, GD-03)", Key: an.Moodboard})
	}
	if ai.Vision != "" {
		sec = append(sec, skills.Section{Type: "text", Title: "Hình ảnh (GPT-4o Vision)", Text: ai.Vision})
	}
	switch {
	case ai.NoSpeech:
		sec = append(sec, skills.Section{Type: "notice", Title: "Bóc băng", Text: "Không có thoại (E4): footage không có tiếng, bỏ bước bóc băng."})
	case len(ai.Transcripts) > 0:
		lines := []string{}
		for _, t := range ai.Transcripts {
			lines = append(lines, fmt.Sprintf("%s: %d câu, file %s", t.Source, t.Cues, t.Key))
			if t.Preview != "" {
				lines = append(lines, "  "+t.Preview)
			}
		}
		sec = append(sec, skills.Section{Type: "text", Title: "Bóc băng (Whisper, .srt mốc mili-giây)", Text: strings.Join(lines, "\n")})
	}
	for _, e := range ai.Errors {
		sec = append(sec, skills.Section{Type: "notice", Title: "Bước AI chưa xong (E8)", Text: e + " Kết quả FFmpeg vẫn giữ."})
	}
	if ai.Simulated {
		sec = append(sec, skills.Section{Type: "notice", Title: "AI mô phỏng", Text: "Chưa có OPENAI_API_KEY trên máy chủ: bóc băng và phân tích hình là bản mô phỏng."})
	}
	if len(picks) == 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Không khớp khóa học (E6)", Text: "Không bài học nào trong Playbook gần với video mẫu. Hai hướng dưới đây lập từ phân tích, không dựa trên bài học nào."})
	}
	dirs := Directions(picks, an.Reference, in.Niche, in.ChangeNote)
	opts := make([]skills.Option, 0, 2)
	for _, d := range dirs {
		opts = append(opts, skills.Option{Title: d.Title, Lines: []string{"Ý tưởng: " + d.Idea, "Bài học: " + d.Lesson, "Nhịp cắt: " + d.Pace,
			"Font: " + d.Fonts, "Màu / LUT: " + d.Color, "Bộ phần mềm: " + d.Software, fmt.Sprintf("Nhạc: %d BPM · mood %s", d.BPM, d.Mood),
			"Luồng: " + FlowLabels[d.Flow]}})
	}
	sec = append(sec, skills.Section{Type: "options", Title: "2 hướng đạo diễn", Options: opts})
	rep.Sections = sec
	rep.Data, _ = json.Marshal(map[string]any{"directions": dirs}) // read by Skill 04 after the CEO picks one
	return skills.Decorate(rep, in)
}
