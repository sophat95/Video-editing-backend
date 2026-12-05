// Package build is Skill 05 (QT-06): after Gate 4 the editing-PC agent builds ~80% of the project in parts that do
// not stop each other (BR-04): Auto-Editor rough cut (.xml) with subtitles moved onto the cut timeline, an After
// Effects project from a generated .jsx, a Blender draft from a copy of the .blend template, and exactly 2 thumbnails
// (BR-06). Gate 5 lists each part, its files, errors with a log excerpt and the AEscripts the CEO runs by hand, then
// nothing runs until the CEO presses "Đã xong bản Master" (BR-05).
package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/assets"
	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// QT-06 Q-03 default (build-plan §6: 20 minutes) for the Blender draft render; the render stops there and keeps the frames done (E5).
const BlenderRenderSec = 1200

type state struct {
	AgentJob string `json:"agent_job,omitempty"`
}

// Input is the build_project agent job input.
type Input struct {
	Title            string       `json:"title"`
	Subtitle         string       `json:"subtitle"`
	Niche            string       `json:"niche"`
	Flow             string       `json:"flow"`
	Software         string       `json:"software"`
	Ratio            string       `json:"ratio"`
	FootagePath      string       `json:"footage_path"`
	Music            []string     `json:"music"`     // copies in 02_assets/music
	Templates        []Template   `json:"templates"` // copies in 02_assets/templates
	Design           []string     `json:"design"`    // Ps/Ai copies in 02_assets/design
	Figma            []string     `json:"figma"`
	AEScripts        []Script     `json:"aescripts"`
	Transcripts      []Transcript `json:"transcripts"` // Skill 03 .srt on the store, by footage file
	Needs            Needs        `json:"needs"`
	BlenderRenderSec int          `json:"blender_render_sec"`
}

type Template struct {
	Path string `json:"path"`
	Ext  string `json:"ext"`
}

type Script struct {
	Name  string `json:"name"`
	Group string `json:"group"`
	Use   string `json:"use"`
}

type Transcript struct {
	Source string `json:"source"`
	Key    string `json:"key"`
}

type Needs struct {
	AE      bool `json:"ae"`
	Blender bool `json:"blender"`
	CapCut  bool `json:"capcut"`
}

// Part is one piece of the build as the agent reports it.
type Part struct {
	Part    string   `json:"part"`   // premiere | subtitles | capcut | ae | blender | thumbnails
	Status  string   `json:"status"` // ok | error | skipped
	Files   []string `json:"files"`
	Message string   `json:"message"`
	LogKey  string   `json:"log_key"`
	Log     string   `json:"log_tail"`
}

type Result struct {
	Parts      []Part `json:"parts"`
	Thumbnails []struct {
		Name string `json:"name"`
		Key  string `json:"key"`
	} `json:"thumbnails"`
	Cut []struct {
		Source      string  `json:"source"`
		OriginalSec float64 `json:"original_sec"`
		CutSec      float64 `json:"cut_sec"`
	} `json:"cut"`
	Manual  []Script `json:"manual_scripts"`
	Footage struct {
		Unchanged bool `json:"unchanged"`
	} `json:"footage"`
	Launched []string `json:"launched"`
	Notes    []string `json:"notes"`
}

var partLabel = map[string]string{"premiere": "Cắt khoảng lặng (Auto-Editor → Premiere .xml)", "subtitles": "Phụ đề theo timeline đã cắt",
	"capcut": "Bản CapCut", "ae": "After Effects (.aep)", "blender": "Blender (.blend + render nháp)", "thumbnails": "Thumbnail (2 mẫu)"}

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
				rep, u, err := skills.Run("skill_05", in)
				if err == nil {
					rep.Sections = append([]skills.Section{{Type: "notice", Title: "Báo cáo mô phỏng", Text: "Chưa ghép đôi máy dựng nên Skill 05 chưa dựng gì thật."}}, rep.Sections...)
				}
				return rep, u, err
			}
		}
		job, err := NewInput(ctx, tx, projectID, in)
		if err != nil {
			return nil, nil, err
		}
		input, _ := json.Marshal(map[string]any{"build": job, "resume_job_id": in.JobID.String()})
		if err := tx.QueryRow(ctx, `INSERT INTO agent_jobs (kind, project_id, input) VALUES ('build_project', $1, $2) RETURNING id::text`, projectID, input).Scan(&st.AgentJob); err != nil {
			return nil, nil, err
		}
		b, _ := json.Marshal(st)
		if _, err := tx.Exec(ctx, `UPDATE jobs SET payload = $2 WHERE id = $1`, in.JobID, b); err != nil {
			return nil, nil, err
		}
		parts := []string{"Auto-Editor", "phụ đề"}
		if job.Needs.AE {
			parts = append(parts, "After Effects")
		}
		if job.Needs.Blender {
			parts = append(parts, "Blender")
		}
		parts = append(parts, "2 thumbnail")
		return nil, nil, &skills.Wait{Status: "waiting", Msg: "Chờ máy dựng dựng 80%: " + strings.Join(parts, ", ") + ". Footage và kho 4TB chỉ đọc."}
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
		msg := "Máy dựng không dựng được"
		if errText != nil {
			msg += ": " + *errText
		}
		return nil, nil, &skills.StepError{Msg: msg + ". Sửa rồi bấm Chạy lại."}
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, nil, &skills.StepError{Msg: "Kết quả dựng của máy dựng không đọc được."}
	}
	return BuildReport(in, res), nil, nil
}

// NewInput gathers what Skill 05 builds from: the Gate 3 direction, the Gate 4 copies and the Skill 03 transcripts.
func NewInput(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (Input, error) {
	chosen, _, err := assets.ChosenDirection(ctx, tx, projectID)
	if err != nil {
		return Input{}, err
	}
	if chosen.Flow == "" {
		chosen.Flow = "speed_edit"
	}
	job := Input{Title: in.Client, Subtitle: in.Job, Niche: in.Niche, Flow: chosen.Flow, Software: chosen.Software, Ratio: in.Specs["ratio"],
		FootagePath: in.FootagePath, Music: []string{}, Templates: []Template{}, Design: []string{}, Figma: []string{}, AEScripts: []Script{},
		Transcripts: []Transcript{}, BlenderRenderSec: BlenderRenderSec}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT result FROM agent_jobs WHERE project_id = $1 AND kind = 'gather_assets' AND status = 'done' ORDER BY finished_at DESC LIMIT 1`, projectID).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Input{}, err
	}
	var g assets.Result
	_ = json.Unmarshal(raw, &g)
	for _, m := range g.Music {
		job.Music = append(job.Music, m.Dest)
	}
	for _, t := range g.Templates {
		job.Templates = append(job.Templates, Template{Path: t.Dest, Ext: t.Ext})
	}
	for _, d := range g.Design {
		job.Design = append(job.Design, d.Dest)
	}
	for _, f := range g.Figma {
		job.Figma = append(job.Figma, f.Dest)
	}
	for _, c := range g.AEScripts.Combo {
		job.AEScripts = append(job.AEScripts, Script{Name: c.Name, Group: c.Group, Use: c.Use})
	}
	// Skill 03 transcripts of the footage files (moved onto the cut timeline by the agent, GD-01).
	var tr []byte
	err = tx.QueryRow(ctx, `SELECT payload->'ai'->'transcripts' FROM jobs WHERE project_id = $1 AND kind = 'skill_03' AND status = 'done' AND payload ? 'ai'
		ORDER BY created_at DESC LIMIT 1`, projectID).Scan(&tr)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Input{}, err
	}
	_ = json.Unmarshal(tr, &job.Transcripts)
	if job.Transcripts == nil {
		job.Transcripts = []Transcript{}
	}
	sw := strings.ToLower(chosen.Software)
	hasBlend := false
	for _, t := range job.Templates {
		hasBlend = hasBlend || t.Ext == ".blend"
	}
	job.Needs = Needs{AE: true, Blender: hasBlend || strings.Contains(sw, "blender") || in.Niche == "VFX / Blender 3D",
		CapCut: strings.Contains(strings.ToLower(in.Package), "short") || strings.Contains(strings.ToLower(in.Package), "reels")}
	return job, nil
}

func base(p string) string { return path.Base(strings.ReplaceAll(p, `\`, "/")) }

// BuildReport is the Gate 5 report (QT-06 §15).
func BuildReport(in skills.Input, r Result) skills.Report {
	rep := skills.Report{Question: "Em đã dựng xong 80%. Sếp tinh chỉnh xong và xuất Master vào 04_exports thì bấm \"Đã xong bản Master\" để chạy QC và soạn bài giao hàng ạ.",
		ApproveLabel: "Đã xong bản Master"}
	rows := [][]string{}
	var errs []skills.Section
	for _, p := range r.Parts {
		st := map[string]string{"ok": "Xong", "error": "Lỗi", "skipped": "Bỏ qua"}[p.Status]
		if p.Message != "" {
			st += ": " + p.Message
		}
		var files []string
		for _, f := range p.Files {
			files = append(files, base(f))
		}
		label := partLabel[p.Part]
		if label == "" {
			label = p.Part
		}
		rows = append(rows, []string{label, strings.Join(files, ", "), st})
		if p.Status == "error" {
			t := p.Message
			if p.Log != "" {
				t += "\n--- log ---\n" + p.Log
			}
			errs = append(errs, skills.Section{Type: "notice", Title: "Lỗi: " + label + " (phần khác vẫn chạy, BR-04)", Text: t})
		}
	}
	sec := []skills.Section{{Type: "table", Title: "Đã xong 80% (03_build)", Cols: []string{"Phần", "File", "Trạng thái"}, Rows: rows}}
	for _, c := range r.Cut {
		sec = append(sec, skills.Section{Type: "kv", Title: "Cắt khoảng lặng: " + base(c.Source), Rows: [][]string{{"Gốc", fmt.Sprintf("%.1f giây", c.OriginalSec)},
			{"Sau cắt", fmt.Sprintf("%.1f giây", c.CutSec)}, {"Đã bỏ", fmt.Sprintf("%.1f giây", c.OriginalSec-c.CutSec)}}})
	}
	sec = append(sec, errs...)
	for i, t := range r.Thumbnails {
		sec = append(sec, skills.Section{Type: "image", Title: fmt.Sprintf("Thumbnail %c: %s", 'A'+i, t.Name), Key: t.Key})
	}
	rows = [][]string{}
	for _, s := range r.Manual {
		rows = append(rows, []string{s.Name, s.Group, s.Use})
	}
	if len(rows) > 0 {
		sec = append(sec, skills.Section{Type: "table", Title: "AEscripts sếp cần bấm tay (chỉ có bảng giao diện, E7)", Cols: []string{"Script", "Nhóm", "Dùng cho"}, Rows: rows})
	}
	if !r.Footage.Unchanged {
		sec = append(sec, skills.Section{Type: "notice", Title: "Footage thay đổi trong lúc dựng", Text: "Máy dựng thấy thư mục footage khác trước khi dựng. Agent không ghi vào footage (BR-03); kiểm tra xem có ai chép/sửa file không."})
	}
	for _, n := range r.Notes {
		sec = append(sec, skills.Section{Type: "notice", Title: "Ghi chú của máy dựng", Text: n})
	}
	sec = append(sec, skills.Section{Type: "text", Title: "Phần sếp làm (20%)", Text: "Mở .aep / .xml (Premiere) / .blend / thumbnail trong 03_build, tinh chỉnh keyframe, easing, ánh sáng 3D, màu, rồi xuất bản Master vào 04_exports. AI không xuất Master (BR-01) và không chạy gì cho tới khi sếp bấm \"Đã xong bản Master\" (BR-05)."})
	rep.Sections = sec
	return skills.Decorate(rep, in)
}
