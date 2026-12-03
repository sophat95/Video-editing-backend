package build

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// BR-04 (a failed part is reported, the rest kept), BR-06 (2 thumbnails), E7 (manual AEscripts), BR-05 text.
func TestGate5Report(t *testing.T) {
	var r Result
	_ = json.Unmarshal([]byte(`{"parts":[
		{"part":"premiere","status":"ok","files":["C:\\P\\03_build\\premiere\\rough_cut_01.xml"]},
		{"part":"ae","status":"ok","files":["C:\\P\\03_build\\ae\\project_v01.aep"]},
		{"part":"blender","status":"error","message":"Blender: template .blend không mở được","log_tail":"Error: Not a blend file"},
		{"part":"thumbnails","status":"ok","files":["thumb_A.png","thumb_B.png"],"message":"FFmpeg"}],
		"thumbnails":[{"name":"thumb_A.png","key":"projects/X/03_build/thumbnails/thumb_A.png"},{"name":"thumb_B.png","key":"projects/X/03_build/thumbnails/thumb_B.png"}],
		"cut":[{"source":"D:\\F\\interview.mp4","original_sec":50,"cut_sec":20.4}],
		"manual_scripts":[{"name":"Saber","group":"Glow/VFX","use":"glow"}],"footage":{"unchanged":true}}`), &r)
	rep := BuildReport(skills.Input{}, r)
	txt, imgs := "", 0
	for _, s := range rep.Sections {
		txt += s.Title + " " + s.Text + " "
		for _, row := range s.Rows {
			txt += strings.Join(row, " ") + " "
		}
		if s.Type == "image" && s.Key != "" {
			imgs++
		}
	}
	for _, want := range []string{"rough_cut_01.xml", "project_v01.aep", "Lỗi: Blender (.blend + render nháp) (phần khác vẫn chạy, BR-04)", "Not a blend file",
		"Đã bỏ 29.6 giây", "Saber Glow/VFX glow", `không chạy gì cho tới khi sếp bấm "Đã xong bản Master"`} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in %s", want, txt)
		}
	}
	if strings.Contains(txt, "Footage thay đổi") {
		t.Fatal("unchanged footage must not raise a notice")
	}
	if imgs != 2 || rep.ApproveLabel != "Đã xong bản Master" || rep.OptionCount != 0 {
		t.Fatalf("thumbnails %d, label %q", imgs, rep.ApproveLabel)
	}
}
