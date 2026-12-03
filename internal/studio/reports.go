// Package studio is Skills 07-08 (QT-08 §4 A-F): the CEO's own digital products through Gates S1-S5.
// S1: the editing-PC agent lists candidates from the CEO's product folder, anything with third-party parts is
// rejected with the reason (BR-02, E13). S2: the agent packages the chosen one (plugin tried in After Effects,
// skill linted + ≥3 trigger evals, LUT preview, README, versioned .zip); approval puts the .zip in the catalog as a
// DRAFT product. S3: sales page draft; approval fills the description, the product stays a draft until the CEO
// publishes it himself (BR-03, D15-02). S4: launch post drafts. S5: weekly report of orders to handle and reply
// drafts. Nothing is ever published, posted, sent or refunded by the system (E17).
package studio

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// Candidate is one subfolder of the CEO's product folder as the agent saw it (scan_assets).
type Candidate struct {
	Folder     string `json:"folder"`
	Name       string `json:"name"`
	Type       string `json:"type"` // plugin | skill | template | course
	Files      int    `json:"files"`
	SizeBytes  int64  `json:"size_bytes"`
	Software   string `json:"software"`
	ThirdParty []struct {
		File   string `json:"file"`
		Reason string `json:"reason"`
	} `json:"third_party"`
}

// Card is a Gate S1 option (QT-08 step 4).
type Card struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Source   string `json:"source"`
	Buyer    string `json:"buyer"`
	Problem  string `json:"problem"`
	Software string `json:"software"`
	PriceVND int    `json:"price_vnd"`
	Effort   string `json:"effort"`
}

var typeLabel = map[string]string{"plugin": "Plugin / script AE, Pr", "skill": "Skill AI", "template": "Template / preset / LUT", "course": "Khóa học"}

// Default prices per type (QT-08 Q-03 default: a fixed price per product, set by the CEO at S1).
var defaultPrice = map[string]int{"plugin": 390000, "skill": 290000, "template": 190000, "course": 1290000}

func vnd(v int) string {
	s := fmt.Sprint(v)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	return b.String() + "đ"
}

func cardFor(c Candidate) Card {
	k := Card{Name: c.Name, Type: c.Type, Source: c.Folder, Software: c.Software, PriceVND: defaultPrice[c.Type]}
	switch c.Type {
	case "plugin":
		k.Buyer, k.Problem, k.Effort = "Editor dùng After Effects / Premiere", "Làm nhanh thao tác lặp lại trong "+c.Name, "2-3 ngày (chuẩn hóa, thêm bảng giao diện, chạy thử)"
	case "skill":
		k.Buyer, k.Problem, k.Effort = "Người dùng Claude Code / agent AI", "Quy trình "+c.Name+" chạy được ngay, không phải viết prompt lại", "1-2 ngày (viết SKILL.md, eval)"
	case "template":
		k.Buyer, k.Problem, k.Effort = "Editor, marketer làm video", "Có sẵn "+c.Name+" dùng ngay, đồng nhất màu / chuyển động", "1 ngày (dọn file, xuất preview)"
	case "course":
		k.Buyer, k.Problem, k.Effort = "Người mới học dựng video", "Học "+c.Name+" theo đúng quy trình sếp dùng", "2-3 tuần (đề cương, sếp quay, hậu kỳ)"
	}
	if k.Software == "" {
		k.Software = "—"
	}
	return k
}

// S1Report: up to 5 cards; rejected candidates listed with their reason (D15-01).
func S1Report(cands []Candidate, playbookLessons int, note string, simulated bool) (skills.Report, []Card) {
	rep := skills.Report{Question: "Sếp duyệt làm sản phẩm nào, giá bao nhiêu ạ?", ApproveLabel: "Duyệt sản phẩm"}
	var cards []Card
	rej := [][]string{}
	for _, c := range cands {
		if len(c.ThirdParty) > 0 {
			var why []string
			for _, t := range c.ThirdParty {
				why = append(why, fmt.Sprintf("%s (%s)", t.File, t.Reason))
			}
			rej = append(rej, []string{c.Name, typeLabel[c.Type], strings.Join(why, "; ")})
			continue
		}
		if len(cards) < 5 && typeLabel[c.Type] != "" {
			cards = append(cards, cardFor(c))
		}
	}
	if playbookLessons >= 3 && len(cards) < 5 {
		cards = append(cards, Card{Name: "Khóa học dựng theo sổ tay phong cách", Type: "course", Source: "style_playbooks",
			Buyer: "Người mới học dựng video", Problem: fmt.Sprintf("Học %d công thức nhịp cắt, font, LUT sếp đang dùng", playbookLessons),
			Software: "After Effects, Premiere, Blender", PriceVND: defaultPrice["course"], Effort: "2-3 tuần (đề cương, sếp quay, hậu kỳ)"})
	}
	var sec []skills.Section
	if simulated {
		sec = append(sec, skills.Section{Type: "notice", Title: "Chưa quét kho sản phẩm", Text: "Chưa ghép đôi máy dựng nên chỉ đề xuất từ sổ tay phong cách. Ghép đôi máy dựng và cài \"Kho sản phẩm của sếp\" rồi đề xuất lại."})
	}
	if note != "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Đề xuất lại theo yêu cầu", Text: note})
	}
	opts := make([]skills.Option, 0, len(cards))
	for _, k := range cards {
		opts = append(opts, skills.Option{Title: k.Name, Lines: []string{"Loại: " + typeLabel[k.Type], "Người mua: " + k.Buyer, "Vấn đề giải quyết: " + k.Problem,
			"Phần mềm: " + k.Software, "Giá đề xuất: " + vnd(k.PriceVND), "Thời gian làm: " + k.Effort, "Nguồn: " + k.Source}})
	}
	if len(opts) > 0 {
		sec = append(sec, skills.Section{Type: "options", Title: "Phiếu sản phẩm", Options: opts})
	} else {
		sec = append(sec, skills.Section{Type: "notice", Title: "Chưa có gì để bán", Text: "Không thấy tài sản nào sếp sở hữu toàn quyền trong kho sản phẩm."})
	}
	if len(rej) > 0 {
		sec = append(sec, skills.Section{Type: "table", Title: "Bị loại: có thành phần của bên thứ ba (BR-02, E13)", Cols: []string{"Ý tưởng", "Loại", "Lý do"}, Rows: rej})
	}
	rep.Sections = sec
	rep.OptionCount = len(opts)
	rep.Data, _ = json.Marshal(map[string]any{"cards": cards})
	return rep, cards
}

// PackageResult is what the agent reports for package_product.
type PackageResult struct {
	Files []string `json:"files"`
	Zip   struct {
		Name   string `json:"name"`
		Key    string `json:"key"`
		Size   int64  `json:"size_bytes"`
		SHA256 string `json:"sha256"`
	} `json:"zip"`
	Tests []struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	} `json:"tests"`
	TestedOn   string   `json:"tested_on"`
	PreviewKey string   `json:"preview_key"`
	Readme     string   `json:"readme"`
	Notes      []string `json:"notes"`
}

func S2Report(it Item, r PackageResult, note string) skills.Report {
	rep := skills.Report{Question: "Sếp đã cài thử / xem thử sản phẩm và duyệt bản đóng gói này chưa ạ?", ApproveLabel: "Duyệt bản đóng gói"}
	sec := []skills.Section{{Type: "kv", Title: "Bản đóng gói", Rows: [][]string{{"Sản phẩm", it.Name + " (" + typeLabel[it.Type] + ")"}, {"File", r.Zip.Name},
		{"Dung lượng", fmt.Sprintf("%.1f KB", float64(r.Zip.Size)/1024)}, {"sha256", r.Zip.SHA256}, {"Phiên bản phần mềm đã chạy thử", orDash(r.TestedOn)}}}}
	if note != "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Đóng gói lại theo yêu cầu", Text: note})
	}
	rows := [][]string{}
	failed, evals := 0, 0
	for _, t := range r.Tests {
		st := "Đạt"
		if !t.OK {
			st = "Không đạt"
			failed++
		}
		if strings.HasPrefix(t.Name, "eval") {
			evals++
		}
		rows = append(rows, []string{t.Name, st, t.Detail})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "Kết quả chạy thử", Cols: []string{"Bài kiểm tra", "Kết quả", "Chi tiết"}, Rows: rows})
	if it.Type == "skill" && evals < 3 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Chưa đủ 3 eval (BR-10)", Text: fmt.Sprintf("Skill AI cần ít nhất 3 bài kiểm tra trước Gate S2; hiện có %d. Thêm eval vào thư mục evals/ rồi yêu cầu đóng gói lại.", evals)})
	}
	if it.Type == "plugin" && r.TestedOn == "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Chưa chạy thử trên After Effects / Premiere (BR-09)", Text: "Plugin phải ghi phiên bản đã chạy thử. Cài đường dẫn After Effects trên máy dựng rồi yêu cầu đóng gói lại."})
	}
	if failed > 0 {
		sec = append(sec, skills.Section{Type: "notice", Title: "Có bài kiểm tra không đạt", Text: fmt.Sprintf("%d bài không đạt. Sếp xem chi tiết ở bảng trên trước khi duyệt.", failed)})
	}
	files := []string{}
	for _, f := range r.Files {
		files = append(files, "- "+f)
	}
	sec = append(sec, skills.Section{Type: "text", Title: "File trong gói", Text: strings.Join(files, "\n")})
	if r.Readme != "" {
		sec = append(sec, skills.Section{Type: "text", Title: "README (hướng dẫn cài / học)", Text: r.Readme})
	}
	if r.PreviewKey != "" {
		sec = append(sec, skills.Section{Type: "video", Title: "Video xem trước", Key: r.PreviewKey})
	}
	for _, n := range r.Notes {
		sec = append(sec, skills.Section{Type: "notice", Title: "Ghi chú của máy dựng", Text: n})
	}
	rep.Sections = sec
	rep.Data, _ = json.Marshal(r) // read again when the CEO approves (zip key, sha256, tested_on)
	return rep
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// S3Report: sales page draft (QT-08 step 17-18). Refund policy is the CEO's (Q-04): left as a placeholder.
func S3Report(it Item, softwareTested string, note string) skills.Report {
	rep := skills.Report{Question: "Sếp duyệt nội dung trang bán này chưa ạ? Duyệt xong sản phẩm vẫn là Nháp: sếp tự bấm Mở bán trong Cửa hàng.", ApproveLabel: "Duyệt trang bán"}
	var c Card
	_ = json.Unmarshal(it.Card, &c)
	req := orDash(c.Software)
	if softwareTested != "" {
		req += " (đã chạy thử trên " + softwareTested + ")"
	}
	extra := "Tải về ngay sau khi thanh toán, cập nhật miễn phí mọi bản cùng số phiên bản chính."
	if it.Type == "course" {
		extra = "Học qua video không công khai trong nhóm kín; nhận mã học viên ngay sau khi thanh toán."
	}
	page := fmt.Sprintf("%s\n\n%s\n\nDành cho: %s.\n\nTính năng:\n- [tính năng 1]\n- [tính năng 2]\n- [tính năng 3]\n\nYêu cầu: %s.\nGiá: %s.\n%s\n\nCâu hỏi thường gặp\n- Cài thế nào? Xem README trong gói.\n- Không chạy trên bản phần mềm của tôi? Liên hệ hỗ trợ, ghi rõ phiên bản.\n\nChính sách hoàn tiền: [chính sách của sếp]",
		it.Name, c.Problem, c.Buyer, req, vnd(it.PriceVND), extra)
	sec := []skills.Section{}
	if note != "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Viết lại theo yêu cầu", Text: note})
	}
	sec = append(sec, skills.Section{Type: "draft", Key: "page", Title: "Nháp trang bán (mô tả sản phẩm)", Text: page},
		skills.Section{Type: "notice", Title: "Chưa đăng gì (BR-03)", Text: "Duyệt chỉ lưu mô tả vào sản phẩm Nháp. Không sản phẩm nào chuyển Đang bán cho tới khi sếp tự bấm Mở bán."})
	rep.Sections = sec
	rep.Data, _ = json.Marshal(map[string]any{"drafts": map[string]string{"page": page}})
	return rep
}

// S4Report: launch posts (QT-08 step 30-31).
func S4Report(it Item, url, previewKey, note string) skills.Report {
	rep := skills.Report{Question: "Sếp duyệt bài ra mắt này để sếp đăng chưa ạ?", ApproveLabel: "Duyệt bài ra mắt"}
	d := map[string]string{
		"facebook": fmt.Sprintf("Ra mắt %s! %s. Giá %s. Xem chi tiết: %s", it.Name, typeLabel[it.Type], vnd(it.PriceVND), url),
		"linkedin": fmt.Sprintf("New: %s, built from the workflow we use on client projects. %s. Details: %s", it.Name, typeLabel[it.Type], url),
		"x":        fmt.Sprintf("Mới: %s (%s) %s", it.Name, vnd(it.PriceVND), url),
	}
	sec := []skills.Section{}
	if note != "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Viết lại theo yêu cầu", Text: note})
	}
	if previewKey != "" {
		sec = append(sec, skills.Section{Type: "video", Title: "Clip demo", Key: previewKey})
	}
	sec = append(sec, skills.Section{Type: "draft", Key: "facebook", Title: "Bài Facebook", Text: d["facebook"]},
		skills.Section{Type: "draft", Key: "linkedin", Title: "Bài LinkedIn", Text: d["linkedin"]},
		skills.Section{Type: "draft", Key: "x", Title: "Bài X", Text: d["x"]},
		skills.Section{Type: "notice", Title: "Sếp tự đăng (E17)", Text: "Hệ thống không đăng bài lên mạng xã hội."})
	rep.Sections = sec
	rep.Data, _ = json.Marshal(map[string]any{"drafts": d})
	return rep
}
