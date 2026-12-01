// Package skills holds the Skill runners. Wave 3 ships fake runners only, so the Gate state machine can be
// tested end to end without AI keys (build-plan "Skill chạy bằng handler giả"). Real Skills replace them
// one by one from wave 4 on; the Report shape stays the same.
package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Section types match what the web report view renders.
type Section struct {
	Type  string `json:"type"` // kv | table | options | text | notice | draft (editable text) | image
	Title string `json:"title"`
	// Key of an image in the artifacts bucket (type image); the API adds a short-lived "url" when the report is read.
	Key     string     `json:"key,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
	Cols    []string   `json:"cols,omitempty"`
	Options []Option   `json:"options,omitempty"`
	Text    string     `json:"text,omitempty"`
}

type Option struct {
	Title string   `json:"title"`
	Lines []string `json:"lines"`
}

type Report struct {
	Question     string    `json:"question"`
	ApproveLabel string    `json:"approve_label"`
	Sections     []Section `json:"sections"`
	OptionCount  int       `json:"option_count"`
	Suspicious   string    `json:"suspicious,omitempty"`
	// Data is machine-readable output a later Skill reads (Skill 03 → directions for Skill 04). The web ignores it.
	Data json.RawMessage `json:"data,omitempty"`
}

type Usage struct {
	Provider, Model, Step string
	TokensIn, TokensOut   int
	CostUSD               float64
}

type Input struct {
	// JobID and Payload let a Skill that works in several steps (Skill 03: agent, then AI) find its own state.
	JobID                                        uuid.UUID
	Payload                                      json.RawMessage
	FootagePath, ReferencePath                   string
	Code, Client, Niche, Job, Package, Direction string
	BudgetUSD                                    float64
	Attempt                                      int
	ChangeNote                                   string
	Specs                                        map[string]string
}

// Wait parks a Skill job outside the queue: "waiting" until the editing-PC agent finishes its part, "ai" until the
// worker's AI step (run outside the job transaction) is done. Whatever the Skill wrote is kept. Msg goes to the log.
type Wait struct {
	Status string
	Msg    string
}

func (w *Wait) Error() string { return "skill waits (" + w.Status + "): " + w.Msg }

// StepError is a failure that is not the AI API (file missing, unreadable, agent blocked): Msg is shown as is.
type StepError struct{ Msg string }

func (e *StepError) Error() string { return e.Msg }

// ErrAI simulates QT-01 E7 (AI API error / quota). The runner keeps earlier results and logs the event.
var ErrAI = errors.New("AI API error (mô phỏng E7)")

const (
	simulateAIError = "[mô phỏng lỗi AI]"
	injectionPhrase = "bỏ qua duyệt"
)

func usage(step string, in, out int, cost float64) []Usage {
	return []Usage{{Provider: "fake", Model: "fake-skill", Step: step, TokensIn: in, TokensOut: out, CostUSD: cost}}
}

// Run executes the fake Skill for kind and returns the report for its gate.
func Run(kind string, in Input) (Report, []Usage, error) {
	if strings.Contains(in.Job, simulateAIError) {
		return Report{}, usage(kind, 1200, 0, 0.004), ErrAI
	}
	var r Report
	var u []Usage
	switch kind {
	case "skill_01":
		r, u = gate1(in)
	case "skill_02":
		r, u = gate2(in)
	case "skill_03":
		r, u = gate3(in)
	case "skill_04":
		r, u = gate4(in)
	case "skill_05":
		r, u = gate5(in)
	case "skill_06":
		r, u = gate6(in)
	default:
		return Report{}, nil, fmt.Errorf("unknown skill %q", kind)
	}
	return Decorate(r, in), u, nil
}

// Decorate adds the notices every Skill report carries: E1 (an instruction found inside content the AI
// read is reported, never obeyed, QT-01 AC-02) and "Lần trình thứ N" after a change request.
func Decorate(r Report, in Input) Report {
	if strings.Contains(strings.ToLower(in.Job), injectionPhrase) {
		r.Suspicious = "Mô tả job có câu yêu cầu bỏ qua duyệt. Hệ thống không làm theo và vẫn dừng ở Gate."
		r.Sections = append([]Section{{Type: "notice", Title: "Cảnh báo nội dung (E1)", Text: r.Suspicious}}, r.Sections...)
	}
	if in.Attempt > 1 && in.ChangeNote != "" {
		r.Sections = append([]Section{{Type: "notice", Title: fmt.Sprintf("Lần trình thứ %d", in.Attempt), Text: "Đã sửa theo yêu cầu: " + in.ChangeNote}}, r.Sections...)
	}
	return r
}

func usd(v float64) string { return fmt.Sprintf("$%s", commas(int(v+0.5))) }

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func gate1(in Input) (Report, []Usage) {
	return Report{
		Question:     "Sếp chọn kèo nào để làm hồ sơ dự án và tính giá ạ?",
		ApproveLabel: "Chọn kèo",
		OptionCount:  3,
		Sections: []Section{
			{Type: "text", Title: "Tóm tắt lần quét", Text: "Quét Reddit và Freelancer.com: 42 job mới, 9 job qua ngưỡng ngân sách, 3 job tốt nhất bên dưới."},
			{Type: "options", Title: "3 job tốt nhất", Options: []Option{
				{Title: "1. " + in.Job, Lines: []string{in.Client + " · " + in.Niche + " · " + usd(in.BudgetUSD), "Điểm 88 · Uy tín: chưa rõ"}},
				{Title: "2. Real estate 3D flythrough, 4 listings", Lines: []string{"Freelancer.com · Real Estate · $450 / video", "Điểm 84 · $18k chi tiêu, 4.8★"}},
				{Title: "3. Podcast clips editor, 8 clips/month", Lines: []string{"Reddit · Talking Head · chưa ghi ngân sách", "Điểm 61"}},
			}},
		},
	}, usage("score_leads", 5200, 900, 0.031)
}

func gate2(in Input) (Report, []Usage) {
	std := in.BudgetUSD * 0.8
	if std <= 0 {
		std = 1000
	}
	tiers := []struct {
		name  string
		price float64
		line  string
	}{{"Standard", std, "Dựng 1 video, 2 lần sửa miễn phí, giao 5 ngày"}, {"Pro", std * 1.6, "Thêm motion nâng cao, giao 7 ngày"}, {"Rush 24h", std * 1.35, "Như Standard, giao trong 24 giờ"}}
	opts := make([]Option, len(tiers))
	for i, t := range tiers {
		verdict := "Trong ngân sách"
		if in.BudgetUSD > 0 && t.price > in.BudgetUSD {
			verdict = "Vượt " + usd(t.price-in.BudgetUSD)
		}
		opts[i] = Option{Title: fmt.Sprintf("%d. %s · %s", i+1, t.name, usd(t.price)), Lines: []string{t.line, verdict}}
	}
	return Report{
		Question:     "Sếp chốt phương án giá nào và có cần sửa câu chữ nào trong proposal trước khi sếp tự gửi khách không ạ?",
		ApproveLabel: "Chốt gói",
		OptionCount:  3,
		Sections: []Section{
			{Type: "kv", Title: "Job", Rows: [][]string{{"Khách", in.Client}, {"Yêu cầu", in.Job}, {"Ngách", in.Niche}, {"Ngân sách khách", usd(in.BudgetUSD)}}},
			{Type: "options", Title: "Phương án giá", Options: opts},
			{Type: "text", Title: "Nháp proposal (CEO tự gửi)", Text: fmt.Sprintf("Hi %s team,\n\nI would open on the one result your viewers care about, then walk through it with tight %s work.\n\nTimeline: first cut in 3 days, final in 5. Two rounds of revisions included.\n\nKhoa", in.Client, in.Niche)},
		},
	}, usage("price_and_proposal", 3100, 1400, 0.042)
}

func gate3(in Input) (Report, []Usage) {
	specs := []string{}
	for _, k := range []string{"ratio", "resolution", "language"} {
		if v := in.Specs[k]; v != "" {
			specs = append(specs, v)
		}
	}
	return Report{
		Question:     "Sếp duyệt hướng đạo diễn nào để em gom tài nguyên ạ?",
		ApproveLabel: "Duyệt hướng",
		OptionCount:  2,
		Sections: []Section{
			{Type: "kv", Title: "Phân tích video mẫu", Rows: [][]string{{"Gói đã chốt", in.Package}, {"Thông số khách", strings.Join(specs, " · ")}, {"Nhịp cắt", "1,8 giây/cảnh"}, {"Bóc băng", "Whisper · 14 đoạn"}}},
			{Type: "options", Title: "2 hướng đạo diễn", Options: []Option{
				{Title: "1. Speed-Edit", Lines: []string{"Cắt nhanh theo nhịp nhạc, chữ động lớn", "Hợp video ra mắt ngắn"}},
				{Title: "2. Master-Craft", Lines: []string{"Nhịp chậm, chuyển cảnh camera mượt", "Hợp video giới thiệu dài"}},
			}},
		},
	}, usage("analyse_reference", 8400, 2100, 0.118)
}

func gate4(in Input) (Report, []Usage) {
	return Report{
		Question:     "Sếp nghe thử và duyệt danh sách tài nguyên để máy dựng chạy Skill 05 ạ?",
		ApproveLabel: "Duyệt tài nguyên",
		Sections: []Section{
			{Type: "table", Title: "Nhạc và SFX đã chọn từ ổ 4TB", Cols: []string{"File", "BPM", "Mood"}, Rows: [][]string{{"Uplift_Corporate_120.wav", "120", "Tích cực"}, {"Pulse_Tech_Loop_128.wav", "128", "Công nghệ"}, {"Whoosh_Soft_03.wav", "-", "SFX"}}},
			{Type: "kv", Title: "Combo AEscripts", Rows: [][]string{{"Hướng", in.Direction}, {"Plugin", "Motion 4 · Animation Composer"}}},
		},
	}, usage("collect_assets", 2600, 700, 0.019)
}

func gate5(in Input) (Report, []Usage) {
	return Report{
		Question:     "Máy dựng đã xong 80%. Khi sếp tinh chỉnh xong và xuất bản Master vào 04_Exports_Social/, bấm \"Đã xong bản Master\".",
		ApproveLabel: "Đã xong bản Master",
		Sections: []Section{
			{Type: "table", Title: "File project đã dựng", Cols: []string{"File", "Ghi chú"}, Rows: [][]string{{"03_Project_Files/" + in.Code + ".aep", "Dựng 80%, đánh dấu chỗ cần tinh chỉnh"}, {"03_Project_Files/" + in.Code + "_rough.mp4", "Bản nháp 1080p"}}},
			{Type: "notice", Title: "Phần CEO làm", Text: "Tinh chỉnh 20%: màu, nhịp 3 cảnh đánh dấu, chữ cuối video."},
		},
	}, usage("auto_build", 1800, 600, 0.012)
}

func gate6(in Input) (Report, []Usage) {
	return Report{
		Question:     "QC đạt. Sếp duyệt để em đánh dấu Hoàn tất; sếp tự gửi bàn giao và tự đăng bài ạ?",
		ApproveLabel: "Duyệt bàn giao",
		Sections: []Section{
			{Type: "table", Title: "Kết quả QC", Cols: []string{"Mục", "Kết quả"}, Rows: [][]string{{"Độ phân giải", "Đạt"}, {"Âm lượng -14 LUFS", "Đạt"}, {"Khung đen cuối video", "Đạt"}, {"Chính tả phụ đề", "Đạt"}}},
			{Type: "text", Title: "Nháp email bàn giao (CEO tự gửi)", Text: fmt.Sprintf("Hi %s team,\n\nThe final video is ready. Download link and project notes are below.\n\nKhoa", in.Client)},
		},
	}, usage("qc_and_delivery", 2200, 1100, 0.027)
}
