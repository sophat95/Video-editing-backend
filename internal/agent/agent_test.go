package agent

import (
	"strings"
	"testing"
)

func TestSafeNameKeepsUploadsUnderTheirPrefix(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":       "passwd",
		`..\..\Windows\win.ini`:  "win.ini",
		"render nháp v1.mp4":     "render_nh_p_v1.mp4",
		".env":                   "env",
		"clip_01-final.MOV":      "clip_01-final.MOV",
		strings.Repeat("a", 300): strings.Repeat("a", 120),
	}
	for in, want := range cases {
		if got := safeName(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestPairingCode(t *testing.T) {
	c, err := pairingCode()
	if err != nil || len(c) != 9 || c[4] != '-' || strings.ContainsAny(c, "01OI") {
		t.Fatalf("code %q %v", c, err)
	}
	if normalizeCode(" abcd efgh ") != "ABCD-EFGH" || normalizeCode("abcd-efgh") != "ABCD-EFGH" {
		t.Fatal("normalize")
	}
	tok, _ := randomToken()
	if !strings.HasPrefix(tok, TokenPrefix) || len(tok) < 40 || hashSecret(tok) == tok {
		t.Fatal(tok)
	}
}
