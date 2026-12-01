package assets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

func TestBriefFromDirection(t *testing.T) {
	b := NewBrief("UI Motion", Chosen{Flow: "speed_edit", BPM: 120, Mood: "Hopeful", Software: "After Effects + Figma"})
	if b.Music.BPM != 120 || b.Music.Mood != "Hopeful" || b.Music.Tolerance != 5 || b.Music.Count != 3 || b.Music.PreviewSec != 30 {
		t.Fatalf("music: %+v", b.Music)
	}
	if strings.Join(b.Templates.Exts, ",") != ".aep,.mogrt" || !contains(b.SFX.Categories, "click") || !contains(b.AEScripts.Groups, "UI Motion") {
		t.Fatalf("brief: %+v", b)
	}
	m := NewBrief("VFX / Blender 3D", Chosen{Flow: "master_craft", Software: "Blender + After Effects"})
	if m.Music.BPM != 95 || m.Music.Mood != "Epic" || !contains(m.Templates.Exts, ".blend") || !contains(m.AEScripts.Groups, "Glow/VFX") || !contains(m.SFX.Categories, "ambience") {
		t.Fatalf("fallback brief: %+v", m)
	}
	if e := templateExts("Premiere Pro + Auto-Editor + Photoshop"); strings.Join(e, ",") != ".prproj,.mogrt" {
		t.Fatalf("premiere exts %v", e)
	}
}

func TestParseFigmaLink(t *testing.T) {
	k, n, err := ParseLink("https://www.figma.com/design/AbCdEf123456/Orbit-App?node-id=12-34&t=x")
	if err != nil || k != "AbCdEf123456" || n != "12:34" {
		t.Fatalf("%q %q %v", k, n, err)
	}
	if _, _, err := ParseLink("https://evil.example/design/AbCdEf123456"); err == nil {
		t.Fatal("non-figma host accepted")
	}
}

func TestFigmaExportFramesOfFirstPage(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path+"?"+r.URL.RawQuery)
		if r.Header.Get("X-Figma-Token") != "tok" {
			w.WriteHeader(403)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/files/"):
			json.NewEncoder(w).Encode(map[string]any{"document": map[string]any{"children": []any{map[string]any{"children": []any{
				map[string]any{"id": "1:2", "name": "Home", "type": "FRAME"}, map[string]any{"id": "1:3", "name": "note", "type": "TEXT"},
				map[string]any{"id": "1:4", "name": "Pricing", "type": "FRAME"}}}}}})
		case strings.HasPrefix(r.URL.Path, "/v1/images/"):
			json.NewEncoder(w).Encode(map[string]any{"images": map[string]string{"1:2": "https://s3/1.png", "1:4": "https://s3/2.png"}})
		}
	}))
	defer srv.Close()
	out, err := Figma{Token: "tok", BaseURL: srv.URL}.Export(context.Background(), "https://www.figma.com/design/AbCdEf123456/Orbit")
	if err != nil || len(out) != 4 || out[0].Name != "Home" || out[0].Format != "png" || out[2].Format != "svg" {
		t.Fatalf("%v %+v", err, out)
	}
	if !strings.Contains(calls[1], "scale=2") || !strings.Contains(calls[1], "ids=1%3A2%2C1%3A4") {
		t.Fatalf("calls %v", calls)
	}
	if _, err := (Figma{Token: "bad", BaseURL: srv.URL}).Export(context.Background(), "https://www.figma.com/design/AbCdEf123456/Orbit"); err == nil || !strings.Contains(err.Error(), "token sai") {
		t.Fatalf("bad token: %v", err)
	}
	if _, err := (Figma{}).Export(context.Background(), "x"); err != ErrNoFigmaToken {
		t.Fatal("no token must be ErrNoFigmaToken")
	}
}

// D12-03 (Deep Glow not installed), E4 deviation, BR-05 text, preview audio sections.
func TestGate4Report(t *testing.T) {
	var r Result
	_ = json.Unmarshal([]byte(`{"index":{"files":1200,"scanned_at":"2026-12-01","age_days":0,"query_ms":12},
		"music":[{"dest":"C:\\P\\02_assets\\music\\uplift_120.wav","bpm":120,"mood":"Hopeful","bpm_diff":0,"mood_match":true,"preview_key":"projects/X/02_assets/previews/preview_1.mp3"},
		         {"dest":"C:\\P\\02_assets\\music\\dawn_118.wav","bpm":118,"mood":"Hopeful","bpm_diff":-2,"mood_match":true,"preview_key":"p2"},
		         {"dest":"C:\\P\\02_assets\\music\\drive_131.wav","bpm":131,"mood":"Energetic","bpm_diff":11,"deviation":true,"preview_key":"p3"}],
		"aescripts":{"combo":[{"name":"Saber","group":"Glow/VFX","use":"glow"}],"missing":[{"name":"Deep Glow","group":"Glow/VFX","alternative":"Saber"}]}}`), &r)
	b := NewBrief("Real Estate", Chosen{Flow: "master_craft", BPM: 120, Mood: "Hopeful"})
	rep := BuildReport(skills.Input{Niche: "Real Estate"}, b, r, nil)
	txt, audio := "", 0
	for _, s := range rep.Sections {
		txt += s.Title + " " + s.Text + " "
		for _, row := range s.Rows {
			txt += strings.Join(row, " ") + " "
		}
		if s.Type == "audio" && s.Key != "" {
			audio++
		}
	}
	for _, want := range []string{"Deep Glow (Glow/VFX) chưa cài, không có trong combo, thay bằng Saber", "Lệch chuẩn: +11 BPM, khác mood",
		"Không đủ nhạc khớp (E4)", "không thuộc ngách UI Motion (BR-05)", "uplift_120.wav"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in %s", want, txt)
		}
	}
	if audio != 3 || rep.OptionCount != 0 || rep.ApproveLabel != "OK chạy tiếp" {
		t.Fatalf("audio %d, options %d", audio, rep.OptionCount)
	}
}
