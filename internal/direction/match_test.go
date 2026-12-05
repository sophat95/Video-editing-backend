package direction

import (
	"strings"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

func f(v float64) *float64 { return &v }
func s(v string) *string   { return &v }

var ref20 = &Reference{Path: `D:\ref.mp4`, DurationSec: 60, Cuts: 20, CutsPerMin: 20, AvgShotSec: 2.9}

func TestMatchByPaceAndNiche(t *testing.T) {
	pbs := []Playbook{
		{Course: "Khóa SaaS Motion", Lesson: "Bài 4", CutsPerMin: f(22), Niche: s("UI Motion"), Flow: "speed_edit"},
		{Course: "Khóa Real Estate", Lesson: "Bài 2", CutsPerMin: f(6), Niche: s("Real Estate"), Flow: "master_craft"},
		{Course: "Khóa Reels", Lesson: "Bài 1", CutsPerMin: f(16), Flow: "speed_edit"},
	}
	got := Match(pbs, ref20, "UI Motion")
	if len(got) != 2 || got[0].Playbook.Course != "Khóa SaaS Motion" || got[1].Playbook.Course != "Khóa Reels" {
		t.Fatalf("picks: %+v", got)
	}
	// No reference (E7): niche decides.
	if g := Match(pbs, nil, "Real Estate"); len(g) != 1 || g[0].Playbook.Course != "Khóa Real Estate" {
		t.Fatalf("no reference: %+v", g)
	}
	if g := Match(nil, ref20, "UI Motion"); len(g) != 0 {
		t.Fatal("empty playbook must match nothing")
	}
}

// BR-01..03, E6, D11-03, D11-06.
func TestDirectionsAlwaysTwoWithOneFlowEach(t *testing.T) {
	for _, tc := range []struct {
		name  string
		picks []Pick
		ref   *Reference
	}{
		{"empty playbook", nil, ref20},
		{"no reference", nil, nil},
		{"slow reference", nil, &Reference{CutsPerMin: 6, AvgShotSec: 10}},
		{"one match", Match([]Playbook{{Course: "K", Lesson: "B", CutsPerMin: f(21), Flow: "speed_edit"}}, ref20, "UI Motion"), ref20},
	} {
		d := Directions(tc.picks, tc.ref, "UI Motion", "")
		if d[0].Flow == "" || d[1].Flow == "" || FlowLabels[d[0].Flow] == "" || FlowLabels[d[1].Flow] == "" {
			t.Fatalf("%s: flows %q %q", tc.name, d[0].Flow, d[1].Flow)
		}
		if len(tc.picks) < 2 && d[0].Flow == d[1].Flow {
			t.Fatalf("%s: the two options must differ when not both from playbooks", tc.name)
		}
		for i, x := range d {
			matched := i < len(tc.picks)
			if !matched && x.Lesson != "không khớp khóa học" {
				t.Fatalf("%s: unmatched lesson %q", tc.name, x.Lesson)
			}
			if !strings.HasPrefix(x.Title, []string{"1. ", "2. "}[i]) {
				t.Fatalf("title %q", x.Title)
			}
		}
	}
	d := Directions(Match([]Playbook{{Course: "Khóa SaaS", Lesson: "Bài 4", CutsPerMin: f(21), Flow: "master_craft", Software: "AE + Blender"}}, ref20, "UI Motion"), ref20, "UI Motion", "")
	if d[0].Lesson != "Khóa SaaS – Bài 4" || d[0].Flow != "master_craft" || d[0].Software != "AE + Blender" || d[1].Flow != "speed_edit" {
		t.Fatalf("matched: %+v", d)
	}
}

func TestReportShape(t *testing.T) {
	an := Analysis{Reference: ref20, Moodboard: "projects/X/01_brief/moodboard.jpg"}
	an.Footage.Files, an.Footage.WithAudio, an.Footage.Unchanged = 2, 1, true
	rep := buildReport(skills.Input{Niche: "UI Motion"}, an, AIResult{NoSpeech: true}, nil, "KHOA-PC")
	txt := ""
	img := false
	for _, sec := range rep.Sections {
		txt += sec.Title + " " + sec.Text + " "
		for _, r := range sec.Rows {
			txt += strings.Join(r, " ") + " "
		}
		img = img || (sec.Type == "image" && sec.Key == an.Moodboard)
	}
	if rep.OptionCount != 2 || !img || !strings.Contains(txt, "20.0 cắt/phút") || !strings.Contains(txt, "Không có thoại") ||
		!strings.Contains(txt, "Không khớp khóa học") || !strings.Contains(txt, "không file nào bị đổi") {
		t.Fatalf("report: %s", txt)
	}
}
