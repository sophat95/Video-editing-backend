//go:build integration

package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Wave 14 acceptance (build-plan D14-03..06) on the server side; QC itself runs in apps/desktop/test/qc.test.js.

// toGate5 runs a project to Gate 5 with the agent (Skill 05 result simulated).
func (e *g4Env) toGate5(client string) string {
	e.t.Helper()
	id := e.toBuilding(client, "UI Motion")
	jobID, _ := e.buildJob()
	e.finish(jobID, map[string]any{"status": "done", "result": map[string]any{"parts": []any{}, "footage": map[string]any{"unchanged": true}}})
	e.drain()
	if e.status(id) != "g5" {
		e.t.Fatalf("status %s", e.status(id))
	}
	return id
}

func (e *g4Env) qcJob() (string, map[string]any) {
	e.t.Helper()
	n := e.next(e.tok, 1)
	if n.Status != 200 {
		e.t.Fatalf("agent next: %d %v", n.Status, n.Body)
	}
	job := n.Body["job"].(map[string]any)
	if job["kind"] != "qc_master" {
		e.t.Fatalf("kind %v", job["kind"])
	}
	return job["id"].(string), job["input"].(map[string]any)["qc"].(map[string]any)
}

func qcResult(code string) map[string]any {
	return map[string]any{
		"master": map[string]any{"name": "Volt_Master_v2.mov", "sha256_before": "aa11", "sha256_after": "aa11", "width": 1920, "height": 1080, "ratio": "16:9", "fps": 25, "duration_sec": 30},
		"checks": []any{map[string]any{"item": "specs", "ok": true, "detail": "1920x1080 (16:9)"},
			map[string]any{"item": "black", "ok": false, "detail": "1 đoạn khung đen", "timecodes": []string{"00:12–00:13"}},
			map[string]any{"item": "audio", "ok": true, "detail": "đỉnh cao nhất -3.0 dBFS"}},
		"highlights": []any{map[string]any{"t": 5, "text": "Logo"}},
		"demo":       map[string]any{"path": `C:\P\04_exports\demo_15s.mp4`, "key": "projects/" + code + "/04_exports/demo_15s.mp4", "start_sec": 3, "duration_sec": 15, "subtitles": "srt"},
	}
}

func TestD14_QCDeliveryAndFollowUp(t *testing.T) {
	e := newG4Env(t)
	id := e.toGate5("Volt Six")
	code := e.code(id)
	var mailBefore int
	_ = e.d.DB.QueryRow(context.Background(), `SELECT count(*) FROM mail_outbox`).Scan(&mailBefore)
	if r := e.decide(id, 5, map[string]any{"action": "approve"}); r.Status != 200 {
		t.Fatalf("Đã xong bản Master: %d %v", r.Status, r.Body)
	}
	e.drain()
	// D14-03: no Master in 04_exports → QC refused, the CEO exports then presses Chạy lại.
	jobID, q := e.qcJob()
	if q["demo_sec"] != float64(15) || q["clip_dbfs"] != float64(0) {
		t.Fatalf("qc input: %v", q)
	}
	e.finish(jobID, map[string]any{"status": "failed", "error": "E2: Em chưa thấy bản Master trong 04_exports"})
	e.drain()
	if lj := e.lastJob(id); lj["status"] != "failed" || !strings.Contains(fmt.Sprint(lj["message"]), "Em chưa thấy bản Master trong 04_exports") {
		t.Fatalf("D14-03: %v", lj)
	}
	if n := e.count(`SELECT count(*) FROM gate_reports WHERE project_id = $1 AND gate = 6`, id); n != 0 {
		t.Fatal("no QC report without a Master")
	}
	if r := e.do(e.c, "POST", "/api/v1/projects/"+id+"/retry", e.token, map[string]any{}); r.Status != 200 {
		t.Fatalf("retry: %d %v", r.Status, r.Body)
	}
	e.drain()
	jobID, _ = e.qcJob()
	e.store.Put(context.Background(), "projects/"+code+"/04_exports/demo_15s.mp4", []byte("mp4"), "video/mp4")
	e.finish(jobID, map[string]any{"status": "done", "result": qcResult(code)})
	e.drain()
	rep := e.do(e.c, "GET", "/api/v1/projects/"+id+"/gates/6", e.token, nil).Body
	pl := rep["payload"].(map[string]any)
	txt := fmt.Sprint(pl)
	video := ""
	for _, s := range pl["sections"].([]any) {
		if sec := s.(map[string]any); sec["type"] == "video" {
			video = fmt.Sprint(sec["url"])
		}
	}
	if !strings.Contains(txt, "Không đạt: 1 đoạn khung đen") || !strings.Contains(txt, "- 00:05 Logo") || !strings.HasPrefix(video, "http") {
		t.Fatalf("gate 6: %s", txt)
	}
	// Approve with an edited delivery message: final texts saved, follow-up reminder due in 48 h.
	edited := "Hi Volt team,\n\nEdited by the CEO.\n"
	if r := e.decide(id, 6, map[string]any{"action": "approve", "drafts": map[string]string{"delivery": edited, "nope": "x"}}); r.Status != 400 || errCode(r) != "INVALID_DRAFTS" {
		t.Fatalf("unknown draft key: %d %v", r.Status, r.Body)
	}
	if r := e.decide(id, 6, map[string]any{"action": "approve", "drafts": map[string]string{"delivery": edited}}); r.Status != 200 {
		t.Fatalf("approve: %d %v", r.Status, r.Body)
	}
	if e.status(id) != "done" {
		t.Fatalf("status %s", e.status(id))
	}
	ms := e.d.Store.(*memStore)
	if f, ok := ms.get("projects/" + code + "/05_delivery/delivery_message.md"); !ok || !strings.Contains(f, "Edited by the CEO.") {
		t.Fatalf("delivery_message.md: %q", f)
	}
	if f, ok := ms.get("projects/" + code + "/05_delivery/followup_48h.md"); !ok || !strings.Contains(f, "5-star review") {
		t.Fatalf("followup_48h.md: %q", f)
	}
	if _, ok := ms.get("projects/" + code + "/05_delivery/social_captions.md"); !ok {
		t.Fatal("captions not saved")
	}
	// D14-05: nothing sent.
	var mailAfter int
	_ = e.d.DB.QueryRow(context.Background(), `SELECT count(*) FROM mail_outbox`).Scan(&mailAfter)
	if mailAfter != mailBefore {
		t.Fatal("D14-05: Gate 6 must not queue any message")
	}
	// D14-06: not due yet → not on "Cần làm hôm nay"; 48 h later (clock simulated) → shown; done → gone.
	due := func() []any {
		return e.do(e.c, "GET", "/api/v1/reminders?due=today", e.token, nil).Body["items"].([]any)
	}
	mine := func(items []any) map[string]any {
		for _, it := range items {
			if m := it.(map[string]any); m["project_code"] == code {
				return m
			}
		}
		return nil
	}
	if mine(due()) != nil {
		t.Fatal("follow-up must not be due right after delivery")
	}
	if m := mine(e.do(e.c, "GET", "/api/v1/reminders", e.token, nil).Body["items"].([]any)); m == nil || m["due"] != false {
		t.Fatalf("open reminders: %v", m)
	}
	if n := e.count(`SELECT count(*) FROM reminders WHERE project_id = $1 AND due_at BETWEEN NOW() + interval '47 hours' AND NOW() + interval '49 hours'`, id); n != 1 {
		t.Fatal("reminder due in 48 h")
	}
	if _, err := e.d.DB.Exec(context.Background(), `UPDATE reminders SET due_at = NOW() - interval '1 minute' WHERE project_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	m := mine(due())
	if m == nil || !strings.Contains(fmt.Sprint(m["text"]), "5-star review") {
		t.Fatalf("D14-06 due: %v", m)
	}
	if r := e.do(e.c, "POST", "/api/v1/reminders/"+fmt.Sprint(m["id"])+"/done", e.token, nil); r.Status != 204 {
		t.Fatalf("done: %d %v", r.Status, r.Body)
	}
	if mine(due()) != nil {
		t.Fatal("done reminder must leave the list")
	}
	if r := e.do(e.c, "POST", "/api/v1/reminders/"+fmt.Sprint(m["id"])+"/done", e.token, nil); r.Status != 404 {
		t.Fatalf("done twice: %d", r.Status)
	}
}
