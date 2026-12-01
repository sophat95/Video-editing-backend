package ai

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

var srtStamp = regexp.MustCompile(`^\d{2}:\d{2}:\d{2},\d{3} --> \d{2}:\d{2}:\d{2},\d{3}$`)

// D11-02 / BR-04: timestamps hh:mm:ss,mmm.
func TestSRTTimeAndFakeFormat(t *testing.T) {
	if SRTTime(3725.25) != "01:02:05,250" || SRTTime(0) != "00:00:00,000" {
		t.Fatal(SRTTime(3725.25))
	}
	srt, _, err := Fake{}.Transcribe(context.Background(), nil, "a.mp3", 12)
	if err != nil {
		t.Fatal(err)
	}
	cues := ParseSRT(srt)
	if len(cues) != 3 {
		t.Fatalf("cues: %d\n%s", len(cues), srt)
	}
	for _, l := range strings.Split(srt, "\n") {
		if strings.Contains(l, "-->") && !srtStamp.MatchString(l) {
			t.Fatalf("bad stamp %q", l)
		}
	}
}

// E5: parts of one file keep the original timeline after merging.
func TestMergeSRTShiftsParts(t *testing.T) {
	a := "1\n00:00:01,000 --> 00:00:02,500\nxin chào\n\n2\n00:00:03,000 --> 00:00:04,000\nhai\n"
	b := "1\n00:00:00,500 --> 00:00:01,250\nba\n"
	got := MergeSRT([]string{a, b}, []float64{0, 1200})
	cues := ParseSRT(got)
	if len(cues) != 3 || cues[2].Start != 1200.5 || cues[2].End != 1201.25 || cues[2].Text != "ba" || !strings.HasPrefix(got, "1\n00:00:01,000") || !strings.Contains(got, "\n3\n00:20:00,500 --> 00:20:01,250\nba") {
		t.Fatalf("merged:\n%s", got)
	}
}

func TestOpenAINeedsKey(t *testing.T) {
	if _, _, err := (OpenAI{}).Transcribe(context.Background(), nil, "a.mp3", 1); err != ErrNoKey {
		t.Fatal(err)
	}
	if _, _, err := (OpenAI{}).Describe(context.Background(), nil); err != ErrNoKey {
		t.Fatal(err)
	}
}
