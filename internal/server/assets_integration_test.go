//go:build integration

package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/assets"
)

// Wave 12 acceptance (build-plan D12-01..06) on the server side; the agent's search/copy is covered by
// apps/desktop/test/assets.test.js and the wave 12 E2E.

type countingFigma struct{ calls atomic.Int32 }

func (f *countingFigma) Export(_ context.Context, link string) ([]assets.FigmaExport, error) {
	f.calls.Add(1)
	if strings.Contains(link, "Forbidden") {
		return nil, fmt.Errorf("token sai hoặc không có quyền xem file (HTTP 403)")
	}
	return []assets.FigmaExport{{Name: "Home", NodeID: "1:2", Format: "png", URL: "https://figma-alpha-api.s3/1.png"}}, nil
}

type g4Env struct {
	*dirEnv
	fig   *countingFigma
	figRn assets.FigmaRunner
}

func newG4Env(t *testing.T) *g4Env {
	d := newDirEnv(t)
	f := &countingFigma{}
	return &g4Env{dirEnv: d, fig: f, figRn: assets.FigmaRunner{DB: d.d.DB, Fig: f, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
}

// toGate4 runs a project of the given niche to Gate 3 with the agent, picks direction 1 and lets Skill 04 start.
func (e *g4Env) toGate4(client, niche, figma string) string {
	e.t.Helper()
	r := e.do(e.c, "POST", "/api/v1/projects", e.token, map[string]any{"client": client, "niche": niche, "job": "Teaser 60s", "budget_usd": 1500})
	if r.Status != 201 {
		e.t.Fatalf("create: %d %v", r.Status, r.Body)
	}
	id := r.Body["id"].(string)
	e.drain()
	e.decide(id, 1, opt(0))
	e.drain()
	e.decide(id, 2, opt(0))
	e.drain()
	body := map[string]any{"answer": "agree", "footage_path": `D:\Footage\` + strings.ReplaceAll(client, " ", ""), "reference_path": `D:\Ref\a.mp4`}
	if figma != "" {
		body["figma_url"] = figma
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/client-response", e.token, body); r.Status != 200 {
		e.t.Fatalf("client-response: %d %v", r.Status, r.Body)
	}
	e.drain()
	e.agentRun(e.code(id), true, false, "")
	e.drain()
	e.aiStep()
	e.drain()
	if r := e.decide(id, 3, opt(0)); r.Status != 200 {
		e.t.Fatalf("gate 3: %d %v", r.Status, r.Body)
	}
	e.drain()
	return id
}

// gatherRun answers the gather_assets job like the agent would; returns the job input brief.
func (e *g4Env) gatherRun(code string, fail string) map[string]any {
	e.t.Helper()
	n := e.next(e.tok, 1)
	if n.Status != 200 {
		e.t.Fatalf("agent next: %d %v", n.Status, n.Body)
	}
	job := n.Body["job"].(map[string]any)
	if job["kind"] != "gather_assets" {
		e.t.Fatalf("kind %v", job["kind"])
	}
	brief := job["input"].(map[string]any)["brief"].(map[string]any)
	if fail != "" {
		e.finish(job["id"].(string), map[string]any{"status": "failed", "error": fail})
		return brief
	}
	pre := "projects/" + code + "/02_assets/"
	for i := 1; i <= 3; i++ {
		e.store.Put(context.Background(), fmt.Sprintf("%spreviews/preview_0%d.mp3", pre, i), []byte("mp3"), "audio/mpeg")
	}
	e.store.Put(context.Background(), pre+"asset_list.md", []byte("# list"), "text/markdown")
	res := map[string]any{
		"index": map[string]any{"files": 1200, "scanned_at": "2026-12-01T08:00:00Z", "age_days": 0.1, "query_ms": 14},
		"music": []any{
			map[string]any{"source": `E:\Lib\Music\Hopeful\uplift_120.wav`, "dest": `C:\P\02_assets\music\uplift_120.wav`, "bpm": 120, "mood": "Hopeful", "bpm_diff": 0, "mood_match": true, "preview_key": pre + "previews/preview_01.mp3"},
			map[string]any{"source": `E:\Lib\Music\Hopeful\dawn_118.wav`, "dest": `C:\P\02_assets\music\dawn_118.wav`, "bpm": 118, "mood": "Hopeful", "bpm_diff": -2, "mood_match": true, "preview_key": pre + "previews/preview_02.mp3"},
			map[string]any{"source": `E:\Lib\Music\Hopeful\sun_124.wav`, "dest": `C:\P\02_assets\music\sun_124.wav`, "bpm": 124, "mood": "Hopeful", "bpm_diff": 4, "mood_match": true, "preview_key": pre + "previews/preview_03.mp3"}},
		"sfx":       []any{map[string]any{"source": `E:\Lib\SFX\whoosh_a.wav`, "dest": `C:\P\02_assets\sfx\whoosh_a.wav`, "category": "whoosh"}},
		"templates": []any{map[string]any{"source": `E:\Lib\Templates\UI\saas.aep`, "dest": `C:\P\02_assets\templates\saas.aep`, "ext": ".aep"}},
		"aescripts": map[string]any{"combo": []any{map[string]any{"name": "Flow", "group": "Easing/Keyframe", "use": "x"}},
			"missing": []any{map[string]any{"name": "Deep Glow", "group": "Glow/VFX", "alternative": ""}}},
		"asset_list_key": pre + "asset_list.md", "launched": []string{"ffprobe", "ffmpeg"},
	}
	e.finish(job["id"].(string), map[string]any{"status": "done", "result": res})
	return brief
}

func (e *g4Env) gate4(id string) map[string]any {
	e.t.Helper()
	r := e.do(e.c, "GET", "/api/v1/projects/"+id+"/gates/4", e.token, nil)
	if r.Status != 200 {
		e.t.Fatalf("gate 4: %d %v", r.Status, r.Body)
	}
	return r.Body
}

// D12-01 (brief + previews), D12-03 (Deep Glow), BR-07 (nothing starts before the decision), "đổi tài nguyên".
func TestD12_GatherAndGate4(t *testing.T) {
	e := newG4Env(t)
	id := e.toGate4("Orbit Four", "UI Motion", "")
	if lj := e.lastJob(id); lj["kind"] != "skill_04" || lj["status"] != "waiting" || !strings.Contains(fmt.Sprint(lj["message"]), "120 BPM ± 5, mood Hopeful") {
		t.Fatalf("waiting: %v", lj)
	}
	brief := e.gatherRun(e.code(id), "")
	m := brief["music"].(map[string]any)
	if m["bpm"] != float64(120) || m["mood"] != "Hopeful" || m["count"] != float64(3) || m["tolerance"] != float64(5) || len(brief["figma"].([]any)) != 0 {
		t.Fatalf("brief: %v", brief)
	}
	e.drain()
	if e.status(id) != "g4" {
		t.Fatalf("status %s", e.status(id))
	}
	rep := e.gate4(id)
	pl := rep["payload"].(map[string]any)
	txt := fmt.Sprint(pl)
	audio := 0
	for _, s := range pl["sections"].([]any) {
		sec := s.(map[string]any)
		if sec["type"] == "audio" && strings.HasPrefix(fmt.Sprint(sec["url"]), "http") {
			audio++
		}
	}
	if audio != 3 || !strings.Contains(txt, "Deep Glow (Glow/VFX) chưa cài, không có trong combo") || !strings.Contains(txt, "Chưa xuất được Figma (E8)") ||
		!strings.Contains(txt, "chưa có link Figma") || pl["approve_label"] != "OK chạy tiếp" {
		t.Fatalf("report (audio %d): %s", audio, txt)
	}
	if e.fig.calls.Load() != 0 {
		t.Fatal("no link → no Figma call")
	}
	// Đổi tài nguyên: a new search that excludes what was copied before.
	if r := e.decide(id, 4, map[string]any{"action": "request_changes", "note": "Nhạc vui hơn"}); r.Status != 200 {
		t.Fatalf("request changes: %d %v", r.Status, r.Body)
	}
	e.drain()
	b2 := e.gatherRun(e.code(id), "")
	ex := fmt.Sprint(b2["exclude"])
	if !strings.Contains(ex, "uplift_120.wav") || !strings.Contains(ex, "saas.aep") || b2["change_note"] != "Nhạc vui hơn" {
		t.Fatalf("exclude: %v", b2)
	}
	e.drain()
	if r := e.decide(id, 4, map[string]any{"action": "approve"}); r.Status != 200 {
		t.Fatalf("approve: %d %v", r.Status, r.Body)
	}
	e.drain()
	if s := e.status(id); s != "building" && s != "g5" {
		t.Fatalf("after Gate 4: %s", s)
	}
}

// BR-05 / D12-06: only UI Motion jobs call Figma; frames go to the agent; a Figma error is E8, not fatal.
func TestD12_FigmaOnlyForUIMotion(t *testing.T) {
	e := newG4Env(t)
	if r := e.do(e.c, "POST", "/api/v1/projects/00000000-0000-0000-0000-000000000000/client-response", e.token,
		map[string]any{"answer": "agree", "footage_path": `D:\F`, "figma_url": "https://evil.example/design/AbCdEf123456"}); r.Status != 422 || errCode(r) != "INVALID_FIGMA_URL" {
		t.Fatalf("bad figma url: %d %v", r.Status, r.Body)
	}
	ui := e.toGate4("Nimbus Four", "UI Motion", "https://www.figma.com/design/AbCdEf123456/Nimbus?node-id=1-2")
	if lj := e.lastJob(ui); lj["status"] != "ai" {
		t.Fatalf("UI Motion with a link waits for the Figma step: %v", lj)
	}
	if _, err := e.figRn.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.drain()
	b := e.gatherRun(e.code(ui), "")
	if f := b["figma"].([]any); len(f) != 1 || f[0].(map[string]any)["url"] != "https://figma-alpha-api.s3/1.png" {
		t.Fatalf("figma exports to agent: %v", b["figma"])
	}
	e.drain()

	re := e.toGate4("Harbor Four", "Real Estate", "https://www.figma.com/design/AbCdEf123456/Ignored")
	if lj := e.lastJob(re); lj["status"] != "waiting" {
		t.Fatalf("Real Estate must not wait for Figma: %v", lj)
	}
	e.figRn.Drain(context.Background())
	b = e.gatherRun(e.code(re), "")
	e.drain()
	if e.fig.calls.Load() != 1 || len(b["figma"].([]any)) != 0 || !strings.Contains(fmt.Sprint(b["templates"]), ".prproj") {
		t.Fatalf("figma calls %d, brief %v", e.fig.calls.Load(), b)
	}
	if !strings.Contains(fmt.Sprint(e.gate4(re)["payload"]), "không thuộc ngách UI Motion (BR-05)") {
		t.Fatal("BR-05 text")
	}

	bad := e.toGate4("Forbidden Four", "UI Motion", "https://www.figma.com/design/AbCdEf123456/Forbidden")
	e.figRn.Drain(context.Background())
	e.drain()
	e.gatherRun(e.code(bad), "")
	e.drain()
	if !strings.Contains(fmt.Sprint(e.gate4(bad)["payload"]), "token sai hoặc không có quyền xem file") {
		t.Fatal("E8 reason missing")
	}
}

// E2: the library drive is not plugged in → failed, retry once it is back.
func TestD12_LibraryDownThenRetry(t *testing.T) {
	e := newG4Env(t)
	id := e.toGate4("Delta Four", "UI Motion", "")
	e.gatherRun(e.code(id), "E2: Ổ 4TB không truy cập được (E:\\Library)")
	e.drain()
	if lj := e.lastJob(id); lj["status"] != "failed" || !strings.Contains(fmt.Sprint(lj["message"]), "Ổ 4TB không truy cập được") {
		t.Fatalf("E2: %v", lj)
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{"footage_path": `D:\x`}); r.Status != 422 {
		t.Fatalf("paths are only for Skill 03: %d", r.Status)
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{}); r.Status != 200 {
		t.Fatalf("retry: %d %v", r.Status, r.Body)
	}
	e.drain()
	e.gatherRun(e.code(id), "")
	e.drain()
	if e.status(id) != "g4" {
		t.Fatalf("after retry: %s", e.status(id))
	}
	// index_library is a device job without a project; gather_assets cannot be created by hand.
	if r := e.do(e.c, "POST", "/api/v1/admin/agent/jobs", e.token, map[string]any{"kind": "index_library"}); r.Status != 201 {
		t.Fatalf("index_library: %d %v", r.Status, r.Body)
	}
	if r := e.do(e.c, "POST", "/api/v1/admin/agent/jobs", e.token, map[string]any{"kind": "gather_assets", "project_id": id}); r.Status != 400 {
		t.Fatalf("gather by hand: %d", r.Status)
	}
}
