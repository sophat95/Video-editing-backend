package ai

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Cue is one subtitle.
type Cue struct {
	Start, End float64
	Text       string
}

var timeLine = regexp.MustCompile(`^(\d{2}):(\d{2}):(\d{2})[,.](\d{3})\s*-->\s*(\d{2}):(\d{2}):(\d{2})[,.](\d{3})`)

func secs(h, m, s, ms string) float64 {
	hi, _ := strconv.Atoi(h)
	mi, _ := strconv.Atoi(m)
	si, _ := strconv.Atoi(s)
	mm, _ := strconv.Atoi(ms)
	return float64(hi*3600+mi*60+si) + float64(mm)/1000
}

// ParseSRT reads cues; malformed blocks are skipped.
func ParseSRT(s string) []Cue {
	var out []Cue
	for _, block := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		for i, l := range lines {
			m := timeLine.FindStringSubmatch(strings.TrimSpace(l))
			if m == nil {
				continue
			}
			text := strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
			if text != "" {
				out = append(out, Cue{Start: secs(m[1], m[2], m[3], m[4]), End: secs(m[5], m[6], m[7], m[8]), Text: text})
			}
			break
		}
	}
	return out
}

// MergeSRT joins the transcripts of audio parts cut from one file (E5: > 25 MB), shifting each part by its offset
// so the timestamps stay those of the original footage, and renumbers the cues.
func MergeSRT(parts []string, offsets []float64) string {
	var b strings.Builder
	n := 0
	for i, p := range parts {
		off := 0.0
		if i < len(offsets) {
			off = offsets[i]
		}
		for _, c := range ParseSRT(p) {
			n++
			fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", n, SRTTime(c.Start+off), SRTTime(c.End+off), c.Text)
		}
	}
	return b.String()
}
