package delivery

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

func TestDraftsLanguageAndContent(t *testing.T) {
	two, fee := 2, 40.0
	en := drafts(draftIn{Client: "Volt", Job: "App teaser 30s", Niche: "UI Motion", Lang: "Tiếng Anh", Master: "Volt_Master_v2.mov", Resolution: "1920x1080",
		DurationSec: 31, Highlights: []Highlight{{T: 5, Text: "Logo"}}, FreeRevisions: &two, RevisionFee: &fee})
	if !strings.Contains(en["delivery"], "Hi Volt team") || !strings.Contains(en["delivery"], "- 00:05 Logo") || !strings.Contains(en["delivery"], "2 free revision rounds; further rounds are $40") ||
		!strings.Contains(en["followup"], "5-star review") || !strings.Contains(en["linkedin"], "#UIMotion") {
		t.Fatalf("en: %v", en)
	}
	vi := drafts(draftIn{Client: "Volt", Job: "Teaser", Niche: "Real Estate", Lang: "Tiếng Việt"})
	if !strings.Contains(vi["delivery"], "Chào Volt") || !strings.Contains(vi["delivery"], "[mốc thời gian]") || !strings.Contains(vi["followup"], "đánh giá 5 sao") {
		t.Fatalf("vi: %v", vi)
	}
	for _, k := range DraftKeys {
		if en[k] == "" || vi[k] == "" {
			t.Fatalf("missing draft %s", k)
		}
	}
	if len([]rune(en["x"])) > 280 {
		t.Fatal("X caption over 280 characters")
	}
}

// D14-01 / D14-02 lines, GD-01, E7, drafts in report data.
func TestGate6Report(t *testing.T) {
	var r Result
	_ = json.Unmarshal([]byte(`{"master":{"name":"Volt_Master_v2.mov","sha256_before":"abcdef0123456789","sha256_after":"abcdef0123456789","width":1920,"height":1080,"ratio":"16:9","fps":25,"duration_sec":30},
		"other_masters":["Volt_Master_v1.mov"],
		"checks":[{"item":"specs","ok":false,"detail":"tỷ lệ 16:9, yêu cầu 9:16"},{"item":"black","ok":false,"detail":"1 đoạn khung đen","timecodes":["00:12–00:13"]},{"item":"audio","ok":true,"detail":"đỉnh cao nhất -3.0 dBFS"}],
		"demo":{"path":"C:\\P\\04_exports\\demo_15s.mp4","key":"projects/X/04_exports/demo_15s.mp4","start_sec":3,"duration_sec":15,"subtitles":"srt"}}`), &r)
	d := drafts(draftIn{Client: "Volt", Job: "Teaser", Niche: "UI Motion"})
	rep := BuildReport(skills.Input{}, r, d, time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC))
	txt, draftKeys, video := "", []string{}, 0
	for _, s := range rep.Sections {
		txt += s.Title + " " + s.Text + " "
		for _, row := range s.Rows {
			txt += strings.Join(row, " ") + " "
		}
		if s.Type == "draft" {
			draftKeys = append(draftKeys, s.Key)
		}
		if s.Type == "video" && s.Key != "" {
			video++
		}
	}
	for _, want := range []string{"Không đạt: tỷ lệ 16:9, yêu cầu 9:16", "Không đạt: 1 đoạn khung đen 00:12–00:13", "Bỏ qua: Volt_Master_v1.mov", "không đổi sau QC",
		"Caption chưa được phép đăng (E7)", "gửi khoảng 10:00 05/12"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in %s", want, txt)
		}
	}
	if strings.Join(draftKeys, ",") != "delivery,followup,linkedin,facebook,x" || video != 1 {
		t.Fatalf("drafts %v video %d", draftKeys, video)
	}
	var data struct {
		Drafts map[string]string `json:"drafts"`
	}
	if json.Unmarshal(rep.Data, &data) != nil || data.Drafts["delivery"] != d["delivery"] {
		t.Fatal("report data must carry the drafts")
	}
}
