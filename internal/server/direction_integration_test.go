//go:build integration

package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/sophat95/Video-editing-backend/internal/ai"
	"github.com/sophat95/Video-editing-backend/internal/direction"
)

// Wave 11 acceptance (build-plan D11-01..06). The test plays the editing-PC agent (FFmpeg results are given as JSON;
// the real FFmpeg run is covered by the wave 11 E2E) and the worker's AI step runs with ai.Fake.

func (m *memMultipart) Put(_ context.Context, key string, body []byte, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = append([]byte(nil), body...)
	return nil
}

func (m *memMultipart) obj(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	return string(b), ok
}

type dirEnv struct {
	*agentEnv
	tok string
	ai  direction.AIRunner
}

func newDirEnv(t *testing.T) *dirEnv {
	a := newAgentEnv(t)
	// D11-06 starts from an empty table; Skill and agent jobs left by an earlier (failed) run must not leak in here.
	for _, q := range []string{`DELETE FROM style_playbooks`, `UPDATE jobs SET status = 'rejected' WHERE status IN ('queued', 'waiting', 'ai', 'running')`,
		`UPDATE agent_jobs SET status = 'failed', lease_until = NULL WHERE status IN ('queued', 'running')`} {
		if _, err := a.d.DB.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	tok, _ := a.pair("KHOA-PC")
	r := direction.AIRunner{DB: a.d.DB, Files: a.store, Transcribe: ai.Fake{}, Describe: ai.Fake{}, Simulated: true, MaxFrames: 9,
		MaxAudio: 25 << 20, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return &dirEnv{agentEnv: a, tok: tok, ai: r}
}

// toGate3 runs Gates 1-2 and the client's yes; Skill 03 is then queued for the agent.
func (e *dirEnv) toGate3(client, footage, ref string) string {
	e.t.Helper()
	id := e.create(client, "Teaser 60s")
	e.drain()
	e.decide(id, 1, opt(0))
	e.drain()
	e.decide(id, 2, opt(0))
	e.drain()
	body := map[string]any{"answer": "agree", "footage_path": footage}
	if ref != "" {
		body["reference_path"] = ref
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/client-response", e.token, body); r.Status != 200 {
		e.t.Fatalf("client-response: %d %v", r.Status, r.Body)
	}
	e.drain()
	return id
}

func (e *dirEnv) jobStatus(id string) string {
	var s string
	if err := e.d.DB.QueryRow(context.Background(), `SELECT status FROM jobs WHERE project_id = $1 AND kind = 'skill_03' ORDER BY created_at DESC LIMIT 1`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// agentRun takes the next agent job, puts its "uploads" in the bucket and reports the analysis (or a failure).
func (e *dirEnv) agentRun(code string, withRef, speech bool, fail string) map[string]any {
	e.t.Helper()
	n := e.next(e.tok, 1)
	if n.Status != 200 {
		e.t.Fatalf("agent next: %d %v", n.Status, n.Body)
	}
	job := n.Body["job"].(map[string]any)
	if job["kind"] != "analyze_reference" {
		e.t.Fatalf("job kind %v", job["kind"])
	}
	in := job["input"].(map[string]any)
	if fail != "" {
		e.finish(job["id"].(string), map[string]any{"status": "failed", "error": fail})
		return in
	}
	dir := "projects/" + code + "/01_brief/"
	an := map[string]any{"footage": map[string]any{"files": 3, "with_audio": 0, "unchanged": true}, "notes": []string{}}
	if withRef {
		var frames []map[string]any
		for i := 0; i < 12; i++ {
			k := fmt.Sprintf("%sref_frame_%02d.jpg", dir, i+1)
			e.store.Put(context.Background(), k, []byte("jpeg"), "image/jpeg")
			frames = append(frames, map[string]any{"key": k, "t": float64(i) * 5})
		}
		e.store.Put(context.Background(), dir+"moodboard.jpg", []byte("jpeg"), "image/jpeg")
		an["moodboard_key"] = dir + "moodboard.jpg"
		an["reference"] = map[string]any{"path": in["reference_path"], "duration_sec": 60.0, "cuts": 20, "cuts_per_min": 20.0, "avg_shot_sec": 2.9, "frames": frames}
	}
	if speech {
		var audio []map[string]any
		for i, off := range []float64{0, 1500} {
			k := fmt.Sprintf("%saudio_01_part%d.mp3", dir, i+1)
			e.store.Put(context.Background(), k, []byte("mp3"), "audio/mpeg")
			audio = append(audio, map[string]any{"source": `D:\Footage\interview.mp4`, "key": k, "offset_sec": off, "duration_sec": 1500.0})
		}
		an["audio"] = audio
		an["footage"].(map[string]any)["with_audio"] = 1
	}
	e.finish(job["id"].(string), map[string]any{"status": "done", "result": an})
	return in
}

func (e *dirEnv) finish(jobID string, body map[string]any) {
	e.t.Helper()
	if r := e.do(e.client(), "POST", "/api/v1/agent/jobs/"+jobID+"/result", e.tok, body); r.Status != 200 {
		e.t.Fatalf("agent result: %d %v", r.Status, r.Body)
	}
}

func (e *dirEnv) aiStep() {
	e.t.Helper()
	if _, err := e.ai.Drain(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *dirEnv) lastJob(id string) map[string]any {
	e.t.Helper()
	lj, _ := e.do(e.c, "GET", "/api/v1/projects/"+id, e.token, nil).Body["project"].(map[string]any)["last_job"].(map[string]any)
	return lj
}

func (e *dirEnv) gate3(id string) map[string]any {
	e.t.Helper()
	r := e.do(e.c, "GET", "/api/v1/projects/"+id+"/gates/3", e.token, nil)
	if r.Status != 200 {
		e.t.Fatalf("gate 3: %d %v", r.Status, r.Body)
	}
	return r.Body
}

func (e *dirEnv) code(id string) string {
	var c string
	if err := e.d.DB.QueryRow(context.Background(), `SELECT code FROM projects WHERE id = $1`, id).Scan(&c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func options(rep map[string]any) int {
	n, _ := rep["payload"].(map[string]any)["option_count"].(float64)
	return int(n)
}

// D11-01, D11-02, D11-03, D11-04, D11-06: the whole Skill 03 path with an empty playbook table.
func TestD11_DirectionWithAgent(t *testing.T) {
	e := newDirEnv(t)
	id := e.toGate3("Orbit CRM", `D:\Footage\orbit`, `D:\Ref\saas.mp4`)
	code := e.code(id)

	// D11-04: while it waits, nothing else runs and no agent job other than the one analysis exists.
	if s := e.jobStatus(id); s != "waiting" {
		t.Fatalf("skill_03 must wait for the agent, got %s", s)
	}
	if lj := e.lastJob(id); lj["kind"] != "skill_03" || lj["status"] != "waiting" || !strings.Contains(fmt.Sprint(lj["message"]), "Chờ máy dựng") {
		t.Fatalf("last_job while waiting: %v", lj)
	}
	e.drain()
	e.drain()
	if n := e.count(`SELECT count(*) FROM agent_jobs WHERE project_id = $1`, id); n != 1 {
		t.Fatalf("agent jobs while waiting: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM gate_reports WHERE project_id = $1 AND gate = 3`, id); n != 0 {
		t.Fatal("no Gate 3 report before the analysis")
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{}); r.Status != 409 || errCode(r) != "NOTHING_TO_RETRY" {
		t.Fatalf("retry while waiting: %d %v", r.Status, r.Body)
	}

	in := e.agentRun(code, true, true, "")
	if in["footage_path"] != `D:\Footage\orbit` || in["reference_path"] != `D:\Ref\saas.mp4` || in["max_frames"] != float64(9) {
		t.Fatalf("agent input: %v", in)
	}
	if s := e.jobStatus(id); s != "queued" {
		t.Fatalf("agent result must re-queue Skill 03, got %s", s)
	}
	e.drain()
	if s := e.jobStatus(id); s != "ai" {
		t.Fatalf("want ai step, got %s", s)
	}
	e.aiStep()
	e.drain()
	if e.status(id) != "g3" || e.jobStatus(id) != "done" {
		t.Fatalf("status %s job %s", e.status(id), e.jobStatus(id))
	}
	if lj := e.lastJob(id); lj["status"] != "done" || lj["message"] != nil {
		t.Fatalf("last_job when done: %v", lj)
	}
	rep := e.gate3(id)
	txt := fmt.Sprint(rep["payload"])
	// D11-01
	if !strings.Contains(txt, "20.0 cắt/phút") {
		t.Fatalf("cuts per minute missing: %s", txt)
	}
	// D11-03 / D11-06
	if n := options(rep); n != 2 {
		t.Fatalf("want 2 directions, got %d", n)
	}
	if strings.Count(txt, "không khớp khóa học") < 2 || !strings.Contains(txt, "Speed-Edit") || !strings.Contains(txt, "Master-Craft") {
		t.Fatalf("directions: %s", txt)
	}
	// Moodboard is presented as an image with a link.
	if !strings.Contains(txt, "moodboard.jpg") || !strings.Contains(txt, "url:") {
		t.Fatalf("moodboard image: %s", txt)
	}
	// D11-02: one merged .srt per source, timestamps hh:mm:ss,mmm, the second part shifted by its offset.
	srt, ok := e.store.obj("projects/" + code + "/01_brief/transcript_01_interview.srt")
	if !ok {
		t.Fatalf("srt not stored; report: %s", txt)
	}
	if !regexp.MustCompile(`(?m)^\d{2}:\d{2}:\d{2},\d{3} --> \d{2}:\d{2}:\d{2},\d{3}$`).MatchString(srt) || !strings.Contains(srt, "00:25:00,000 --> ") {
		t.Fatalf("srt format: %.400s", srt)
	}
	if n := e.count(`SELECT count(*) FROM ai_usage WHERE project_id = $1 AND step IN ('transcribe','vision')`, id); n != 3 {
		t.Fatalf("ai usage rows: %d", n)
	}

	// Request changes: the analysis is reused (no new agent job), only the AI + matching run again.
	if r := e.decide(id, 3, map[string]any{"action": "request_changes", "note": "Nhịp chậm hơn"}); r.Status != 200 {
		t.Fatalf("request_changes: %d %v", r.Status, r.Body)
	}
	e.drain()
	e.aiStep()
	e.drain()
	if n := e.count(`SELECT count(*) FROM agent_jobs WHERE project_id = $1`, id); n != 1 {
		t.Fatalf("request changes must reuse the analysis, agent jobs = %d", n)
	}
	if r2 := e.gate3(id); r2["attempt"] != float64(2) || options(r2) != 2 {
		t.Fatalf("attempt 2: %v", r2)
	}
	if r := e.decide(id, 3, opt(1)); r.Status != 200 {
		t.Fatalf("select option: %d %v", r.Status, r.Body)
	}
}

// BR-01..03 with a matching playbook: the first direction names its lesson; no reference video (E7) and no speech (E4).
func TestD11_PlaybookMatchAndNoReference(t *testing.T) {
	e := newDirEnv(t)
	pb := map[string]any{"course": "Khóa SaaS Motion", "lesson": "Bài 4 – Kinetic UI", "niche": "UI Motion", "cuts_per_min": 21, "flow": "master_craft",
		"software": "After Effects + Blender"}
	if r := e.do(e.c, "POST", "/api/v1/style-playbooks", e.token, pb); r.Status != 201 {
		t.Fatalf("playbook: %d %v", r.Status, r.Body)
	}
	if r := e.do(e.c, "POST", "/api/v1/style-playbooks", e.token, pb); r.Status != 409 || errCode(r) != "PLAYBOOK_TAKEN" {
		t.Fatalf("duplicate playbook: %d %v", r.Status, r.Body)
	}
	if r := e.do(e.c, "POST", "/api/v1/style-playbooks", e.token, map[string]any{"course": "X", "lesson": "Y", "flow": "slow"}); r.Status != 400 {
		t.Fatalf("bad flow: %d", r.Status)
	}
	id := e.toGate3("Nimbus", `D:\Footage\nimbus`, "")
	e.agentRun(e.code(id), false, false, "")
	e.drain()
	e.aiStep()
	e.drain()
	txt := fmt.Sprint(e.gate3(id)["payload"])
	if !strings.Contains(txt, "Khóa SaaS Motion – Bài 4 – Kinetic UI") || !strings.Contains(txt, "Không có thoại") || !strings.Contains(txt, "Không có video mẫu") {
		t.Fatalf("report: %s", txt)
	}
}

// E2/E3: the agent cannot read the path, the job fails, the CEO fixes the path and runs it again.
func TestD11_AgentFailureAndRetry(t *testing.T) {
	e := newDirEnv(t)
	id := e.toGate3("Harbor", `D:\Footage\missing`, `D:\Ref\a.mp4`)
	e.agentRun(e.code(id), true, false, "Không tìm thấy thư mục footage")
	e.drain()
	if s := e.jobStatus(id); s != "failed" {
		t.Fatalf("want failed, got %s", s)
	}
	if n := e.count(`SELECT count(*) FROM project_events WHERE project_id = $1 AND kind = 'skill_error'`, id); n != 1 {
		t.Fatal("skill_error event missing")
	}
	if lj := e.lastJob(id); lj["status"] != "failed" || !strings.Contains(fmt.Sprint(lj["message"]), "Không tìm thấy thư mục footage") {
		t.Fatalf("last_job after failure: %v", lj)
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{"footage_path": "relative/path"}); r.Status != 422 || errCode(r) != "INVALID_PATH" {
		t.Fatalf("relative path: %d %v", r.Status, r.Body)
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{"footage_path": `D:\Footage\harbor`}); r.Status != 200 {
		t.Fatalf("retry: %d %v", r.Status, r.Body)
	}
	e.drain()
	in := e.agentRun(e.code(id), true, false, "")
	if in["footage_path"] != `D:\Footage\harbor` {
		t.Fatalf("retry must use the new path: %v", in)
	}
	e.drain()
	e.aiStep()
	e.drain()
	if e.status(id) != "g3" || options(e.gate3(id)) != 2 {
		t.Fatalf("after retry: %s", e.status(id))
	}
	if r := e.do(e.c, "POST", "/api/v1/admin/agent/jobs", e.token, map[string]any{"kind": "analyze_reference", "project_id": id}); r.Status != 400 {
		t.Fatalf("analyze_reference by hand: %d", r.Status)
	}
}
