package direction

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Analysis is what the agent sends back for analyze_reference (FFmpeg on the editing PC).
type Analysis struct {
	Reference *Reference  `json:"reference"` // nil = no reference video (E7)
	Moodboard string      `json:"moodboard_key"`
	Audio     []AudioPart `json:"audio"`
	Footage   struct {
		Files     int  `json:"files"`
		WithAudio int  `json:"with_audio"`
		Unchanged bool `json:"unchanged"`
	} `json:"footage"`
	Notes []string `json:"notes"`
}

type Reference struct {
	Path        string  `json:"path"`
	DurationSec float64 `json:"duration_sec"`
	Cuts        int     `json:"cuts"`
	CutsPerMin  float64 `json:"cuts_per_min"`
	AvgShotSec  float64 `json:"avg_shot_sec"`
	Frames      []Frame `json:"frames"`
}

type Frame struct {
	Key string  `json:"key"`
	T   float64 `json:"t"`
}

type AudioPart struct {
	Source      string  `json:"source"`
	Key         string  `json:"key"`
	OffsetSec   float64 `json:"offset_sec"`
	DurationSec float64 `json:"duration_sec"`
}

// Pick is a playbook chosen for a direction, with why.
type Pick struct {
	Playbook *Playbook
	Score    float64
	Why      string
}

// Match ranks playbooks against the reference (cut pace) and the project niche (step 8). A playbook counts as a
// match when its cut pace is within 50 % of the reference, or - without a reference (E7) or a pace in the
// playbook - when it is written for the same niche. Returns at most 2, best first; fewer = "không khớp khóa học" (E6).
func Match(pbs []Playbook, ref *Reference, niche string) []Pick {
	var out []Pick
	for i := range pbs {
		p := &pbs[i]
		score, why := 0.0, []string{}
		paceOK := false
		if ref != nil && ref.CutsPerMin > 0 && p.CutsPerMin != nil {
			diff := math.Abs(ref.CutsPerMin-*p.CutsPerMin) / math.Max(ref.CutsPerMin, *p.CutsPerMin)
			if diff <= 0.5 {
				paceOK = true
				score += 1 - diff
				why = append(why, fmt.Sprintf("nhịp %.0f cắt/phút gần video mẫu (%.0f)", *p.CutsPerMin, ref.CutsPerMin))
			}
		}
		nicheOK := p.Niche != nil && *p.Niche == niche
		if nicheOK {
			score += 0.5
			why = append(why, "cùng ngách "+niche)
		}
		noPace := ref == nil || ref.CutsPerMin <= 0 || p.CutsPerMin == nil
		if paceOK || (noPace && nicheOK) {
			out = append(out, Pick{Playbook: p, Score: score, Why: strings.Join(why, ", ")})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > 2 {
		out = out[:2]
	}
	return out
}

// Direction is one of the two Gate 3 options.
type Direction struct {
	Title    string `json:"title"`
	Idea     string `json:"-"`
	Lesson   string `json:"lesson"` // "Khóa – Bài" or "không khớp khóa học"
	Pace     string `json:"-"`
	Fonts    string `json:"fonts"`
	Color    string `json:"color"`
	Software string `json:"software"`
	Flow     string `json:"flow"` // speed_edit | master_craft
	// Music brief for Skill 04 (QT-05 step 3): BPM from the lesson, else from the reference pace; mood from the niche.
	BPM  int    `json:"bpm"`
	Mood string `json:"mood"`
}

// NicheMood is the default music mood per niche (QT-05 §10 moods; the CEO changes it with "yêu cầu sửa").
var NicheMood = map[string]string{"UI Motion": "Hopeful", "VFX / Blender 3D": "Epic", "Real Estate": "Calm", "Talking Head": "Inspiring"}

// musicBPM: a cut every ~3 beats on the reference pace (20 cuts/min → 120 BPM); Master-Craft runs ~25 BPM slower.
func musicBPM(ref *Reference, flow string) int {
	base := 110
	if ref != nil && ref.CutsPerMin > 0 {
		base = int(ref.CutsPerMin*6 + 0.5)
	}
	clamp := func(v, lo, hi int) int { return max(lo, min(hi, v)) }
	if flow == "master_craft" {
		return clamp(base-25, 70, 130)
	}
	return clamp(base, 80, 140)
}

var FlowLabels = map[string]string{"speed_edit": "Speed-Edit (AI dựng 80%)", "master_craft": "Master-Craft (AI làm nền, CEO tinh chỉnh 3D/VFX)"}

var nicheDefaults = map[string]struct{ soft, fonts, color string }{
	"UI Motion":        {"After Effects + Figma", "Sans hình học (Inter, Manrope)", "Nền sáng, màu thương hiệu, tương phản cao"},
	"VFX / Blender 3D": {"Blender + After Effects", "Sans đậm, ít chữ", "Tông điện ảnh, LUT teal & orange nhẹ"},
	"Real Estate":      {"Blender + Premiere Pro + LUT", "Serif thanh lịch cho tiêu đề", "Ánh sáng ban ngày, trắng trung tính"},
	"Talking Head":     {"Premiere Pro + Auto-Editor + Photoshop", "Phụ đề sans đậm, nổi bật từ khóa", "Da tự nhiên, nền giảm bão hòa"},
}

// Directions builds exactly two directions (BR-01) with one flow each (BR-03). Matched playbooks lead; missing ones
// are filled from the analysis and the niche, marked "không khớp khóa học" (BR-02, E6).
func Directions(picks []Pick, ref *Reference, niche, changeNote string) [2]Direction {
	def := nicheDefaults[niche]
	refPace := "không có video mẫu"
	if ref != nil {
		refPace = fmt.Sprintf("%.0f cắt/phút, cảnh TB %.1f giây", ref.CutsPerMin, ref.AvgShotSec)
	}
	// Unmatched slots: a fast cut-to-beat edit and a slower crafted one, so the two options really differ.
	order := []string{"speed_edit", "master_craft"}
	if ref != nil && ref.CutsPerMin > 0 && ref.CutsPerMin < 15 {
		order = []string{"master_craft", "speed_edit"}
	}
	other := map[string]string{"speed_edit": "master_craft", "master_craft": "speed_edit"}
	var out [2]Direction
	for i := 0; i < 2; i++ {
		d := Direction{Lesson: "không khớp khóa học", Fonts: def.fonts, Color: def.color, Software: def.soft}
		if i < len(picks) {
			p := picks[i].Playbook
			d.Lesson = p.Course
			if p.Lesson != "" {
				d.Lesson += " – " + p.Lesson
			}
			d.Flow = p.Flow
			if p.Fonts != "" {
				d.Fonts = p.Fonts
			}
			if p.LUT != "" {
				d.Color = p.LUT
			}
			if p.Software != "" {
				d.Software = p.Software
			}
			pace := "theo video mẫu"
			if p.CutsPerMin != nil {
				pace = fmt.Sprintf("%.0f cắt/phút theo bài học", *p.CutsPerMin)
			}
			if p.BPM != nil {
				pace += fmt.Sprintf(", nhạc %d BPM", *p.BPM)
				d.BPM = *p.BPM
			}
			d.Pace = pace + " (video mẫu: " + refPace + ")"
			d.Idea = "Theo công thức của bài học: " + picks[i].Why
			if p.Notes != "" {
				d.Idea += ". " + firstLine(p.Notes)
			}
		} else {
			d.Flow = order[i]
			if i == 1 && len(picks) == 1 {
				d.Flow = other[out[0].Flow]
			}
			if d.Flow == "speed_edit" {
				d.Idea = "Cắt bám nhịp nhạc, chữ động lớn, giữ nhịp như video mẫu"
				d.Pace = "giữ nhịp video mẫu (" + refPace + ")"
			} else {
				d.Idea = "Nhịp chậm hơn, chuyển cảnh camera mượt, nhấn chất lượng hình 3D/VFX"
				d.Pace = "chậm hơn video mẫu khoảng một nửa (" + refPace + ")"
			}
		}
		if changeNote != "" {
			d.Idea += ". Đã chỉnh theo yêu cầu: " + changeNote
		}
		if d.BPM == 0 {
			d.BPM = musicBPM(ref, d.Flow)
		}
		d.Mood = NicheMood[niche]
		if d.Mood == "" {
			d.Mood = "Hopeful"
		}
		out[i] = d
	}
	for i := range out {
		out[i].Title = fmt.Sprintf("%d. %s · %s", i+1, map[string]string{"speed_edit": "Speed-Edit", "master_craft": "Master-Craft"}[out[i].Flow], shortIdea(out[i]))
	}
	return out
}

func firstLine(s string) string {
	s = strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160])
	}
	return s
}

func shortIdea(d Direction) string {
	if d.Lesson != "không khớp khóa học" {
		return d.Lesson
	}
	return "không khớp khóa học"
}
