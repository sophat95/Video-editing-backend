//go:build integration

package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Wave 13 acceptance (build-plan D13-01..05) on the server side; the tools themselves run in
// apps/desktop/test/build.test.js and the wave 13 E2E.

// toBuilding runs a project through Gate 4 with the agent and approves it: Skill 05 is queued for the agent.
func (e *g4Env) toBuilding(client, niche string) string {
	e.t.Helper()
	id := e.toGate4(client, niche, "")
	e.gatherRun(e.code(id), "")
	e.drain()
	if r := e.decide(id, 4, map[string]any{"action": "approve"}); r.Status != 200 {
		e.t.Fatalf("gate 4: %d %v", r.Status, r.Body)
	}
	e.drain()
	return id
}

func (e *g4Env) buildJob() (string, map[string]any) {
	e.t.Helper()
	n := e.next(e.tok, 1)
	if n.Status != 200 {
		e.t.Fatalf("agent next: %d %v", n.Status, n.Body)
	}
	job := n.Body["job"].(map[string]any)
	if job["kind"] != "build_project" {
		e.t.Fatalf("kind %v", job["kind"])
	}
	return job["id"].(string), job["input"].(map[string]any)["build"].(map[string]any)
}

func TestD13_BuildAndGate5(t *testing.T) {
	e := newG4Env(t)
	id := e.toBuilding("Volt Five", "UI Motion")
	code := e.code(id)
	if lj := e.lastJob(id); lj["kind"] != "skill_05" || lj["status"] != "waiting" || !strings.Contains(fmt.Sprint(lj["message"]), "After Effects") {
		t.Fatalf("waiting: %v", lj)
	}
	jobID, b := e.buildJob()
	if b["title"] != "Volt Five" || b["flow"] != "master_craft" && b["flow"] != "speed_edit" || !strings.Contains(fmt.Sprint(b["music"]), "uplift_120.wav") ||
		!strings.Contains(fmt.Sprint(b["templates"]), "saas.aep") || !strings.Contains(fmt.Sprint(b["aescripts"]), "Flow") || b["blender_render_sec"] != float64(1200) {
		t.Fatalf("build input: %v", b)
	}
	// The agent may read files of its own project only.
	e.store.Put(context.Background(), "projects/"+code+"/01_brief/transcript_01_x.srt", []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), "text/plain")
	get := func(key string) resp {
		return e.do(e.client(), "GET", "/api/v1/agent/jobs/"+jobID+"/files?key="+key, e.tok, nil)
	}
	if r := get("projects/" + code + "/01_brief/transcript_01_x.srt"); r.Status != 200 {
		t.Fatalf("own file: %d %v", r.Status, r.Body)
	}
	for _, k := range []string{"projects/OTHER/01_brief/a.srt", "projects/" + code + "/../OTHER/a.srt", "products/x.zip"} {
		if r := get(k); r.Status != 400 {
			t.Fatalf("%s: %d", k, r.Status)
		}
	}
	if r := get("projects/" + code + "/01_brief/missing.srt"); r.Status != 404 {
		t.Fatalf("missing: %d", r.Status)
	}
	pre := "projects/" + code + "/03_build/thumbnails/"
	e.store.Put(context.Background(), pre+"thumb_A.png", []byte("png"), "image/png")
	e.store.Put(context.Background(), pre+"thumb_B.png", []byte("png"), "image/png")
	e.finish(jobID, map[string]any{"status": "done", "result": map[string]any{
		"parts": []any{map[string]any{"part": "premiere", "status": "ok", "files": []string{`C:\P\03_build\premiere\rough_cut_01.xml`}},
			map[string]any{"part": "ae", "status": "ok", "files": []string{`C:\P\03_build\ae\project_v01.aep`}},
			map[string]any{"part": "blender", "status": "error", "message": "Blender: template .blend không mở được", "log_tail": "Not a blend file"},
			map[string]any{"part": "thumbnails", "status": "ok", "files": []string{"thumb_A.png", "thumb_B.png"}}},
		"thumbnails": []any{map[string]any{"name": "thumb_A.png", "key": pre + "thumb_A.png"}, map[string]any{"name": "thumb_B.png", "key": pre + "thumb_B.png"}},
		"cut":        []any{map[string]any{"source": `D:\F\interview.mp4`, "original_sec": 50, "cut_sec": 20.4}},
		"footage":    map[string]any{"unchanged": true}, "manual_scripts": []any{map[string]any{"name": "Flow", "group": "Easing/Keyframe", "use": "x"}},
	}})
	e.drain()
	if e.status(id) != "g5" {
		t.Fatalf("status %s", e.status(id))
	}
	r := e.do(e.c, "GET", "/api/v1/projects/"+id+"/gates/5", e.token, nil)
	pl := r.Body["payload"].(map[string]any)
	imgs := 0
	for _, s := range pl["sections"].([]any) {
		sec := s.(map[string]any)
		if sec["type"] == "image" && strings.HasPrefix(fmt.Sprint(sec["url"]), "http") {
			imgs++
		}
	}
	if imgs != 2 || pl["approve_label"] != "Đã xong bản Master" || !strings.Contains(fmt.Sprint(pl), "Lỗi: Blender") {
		t.Fatalf("gate 5 (images %d): %v", imgs, pl)
	}
	// D13-04: after Gate 5 nothing runs until "Đã xong bản Master".
	e.drain()
	if n := e.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND status IN ('queued','running','waiting','ai')`, id); n != 0 {
		t.Fatalf("jobs after Gate 5: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM agent_jobs WHERE project_id = $1 AND status IN ('queued','running')`, id); n != 0 {
		t.Fatalf("agent jobs after Gate 5: %d", n)
	}
	if nx := e.next(e.tok, 1); nx.Status != 204 {
		t.Fatalf("agent must get no work: %d %v", nx.Status, nx.Body)
	}
	if r := e.decide(id, 5, map[string]any{"action": "request_changes", "note": "x"}); r.Status == 200 {
		t.Fatal("Gate 5 has no request_changes (BR-05)")
	}
	if r := e.decide(id, 5, map[string]any{"action": "approve"}); r.Status != 200 {
		t.Fatalf("Đã xong bản Master: %d %v", r.Status, r.Body)
	}
	if e.status(id) != "g6" || e.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND kind = 'skill_06'`, id) != 1 {
		t.Fatal("Skill 06 must open after the Master button")
	}
}

// Agent failure (e.g. footage gone) → failed, Chạy lại builds again.
func TestD13_BuildFailureRetry(t *testing.T) {
	e := newG4Env(t)
	id := e.toBuilding("Volt Retry", "UI Motion")
	jobID, _ := e.buildJob()
	e.finish(jobID, map[string]any{"status": "failed", "error": "Không tìm thấy footage tại D:\\F"})
	e.drain()
	if lj := e.lastJob(id); lj["status"] != "failed" || !strings.Contains(fmt.Sprint(lj["message"]), "Không tìm thấy footage") {
		t.Fatalf("failed: %v", lj)
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{}); r.Status != 200 {
		t.Fatalf("retry: %d %v", r.Status, r.Body)
	}
	e.drain()
	if _, b := e.buildJob(); b == nil {
		t.Fatal("no new build job")
	}
	if r := e.do(e.c, "POST", "/api/v1/admin/agent/jobs", e.token, map[string]any{"kind": "build_project", "project_id": id}); r.Status != 400 {
		t.Fatalf("build by hand: %d", r.Status)
	}
}
