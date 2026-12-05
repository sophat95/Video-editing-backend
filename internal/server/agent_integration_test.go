//go:build integration

package server

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/storage"
)

// Wave 10 acceptance (build-plan D10-01..04) with the test acting as the Electron agent.

// memMultipart stands in for MinIO multipart uploads.
type memMultipart struct {
	mu    sync.Mutex
	parts map[string]map[int32][]byte // uploadID -> part -> bytes
	keys  map[string]string           // uploadID -> key
	objs  map[string][]byte
	n     int
}

func newMemMultipart() *memMultipart {
	return &memMultipart{parts: map[string]map[int32][]byte{}, keys: map[string]string{}, objs: map[string][]byte{}}
}

func (m *memMultipart) CreateMultipart(_ context.Context, key, _ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	id := fmt.Sprintf("up-%d", m.n)
	m.parts[id], m.keys[id] = map[int32][]byte{}, key
	return id, nil
}

func (m *memMultipart) PresignPart(_ context.Context, key, uploadID string, part int32) (string, error) {
	return fmt.Sprintf("mem://%s?uploadId=%s&partNumber=%d", key, uploadID, part), nil
}

// put is what the agent's HTTP PUT of a part does; it returns the part's ETag.
func (m *memMultipart) put(url string, b []byte) string {
	var key, id string
	var n int32
	q := url[strings.Index(url, "?")+1:]
	fmt.Sscanf(strings.ReplaceAll(strings.ReplaceAll(q, "uploadId=", ""), "&partNumber=", " "), "%s %d", &id, &n)
	key = strings.TrimPrefix(url[:strings.Index(url, "?")], "mem://")
	_ = key
	m.mu.Lock()
	defer m.mu.Unlock()
	m.parts[id][n] = append([]byte(nil), b...)
	sum := md5.Sum(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (m *memMultipart) CompleteMultipart(_ context.Context, key, uploadID string, parts []storage.Part) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var buf bytes.Buffer
	for _, p := range parts {
		b, ok := m.parts[uploadID][p.Number]
		sum := md5.Sum(b)
		if !ok || p.ETag != `"`+hex.EncodeToString(sum[:])+`"` {
			return fmt.Errorf("bad part %d", p.Number)
		}
		buf.Write(b)
	}
	m.objs[key] = buf.Bytes()
	return nil
}

func (m *memMultipart) AbortMultipart(context.Context, string, string) error { return nil }

func (m *memMultipart) Open(_ context.Context, key string) (io.ReadCloser, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	if !ok {
		return nil, 0, storage.ErrNoObject
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

func (m *memMultipart) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

type agentEnv struct {
	*ceo
	store *memMultipart
}

func newAgentEnv(t *testing.T) *agentEnv {
	st := newMemMultipart()
	e := setupWith(t, func(d *Deps) { d.AgentStore = st })
	c := e.client()
	secret, _ := e.enroll(c)
	tok := e.login(c, secret, time.Now().Add(30*time.Second))
	w := &ceo{env: e, c: c, token: tok, secret: secret, runner: jobs.Runner{DB: e.d.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	return &agentEnv{ceo: w, store: st}
}

// pair creates a code on the "web" and registers an "agent" with it; returns the device token and id.
func (a *agentEnv) pair(name string) (string, string) {
	a.t.Helper()
	p := a.do(a.c, "POST", "/api/v1/admin/agent/pairings", a.token, nil)
	if p.Status != 201 {
		a.t.Fatalf("pairing: %d %v", p.Status, p.Body)
	}
	r := a.do(a.client(), "POST", "/api/v1/agent/register", "", map[string]any{"pairing_code": strings.ToLower(strings.ReplaceAll(p.Body["code"].(string), "-", "")),
		"name": name, "platform": "win32-x64", "agent_version": "0.1.0"})
	if r.Status != 201 {
		a.t.Fatalf("register: %d %v", r.Status, r.Body)
	}
	return r.Body["token"].(string), r.Body["device"].(map[string]any)["id"].(string)
}

func (a *agentEnv) next(tok string, wait int) resp {
	return a.do(a.client(), "GET", fmt.Sprintf("/api/v1/agent/jobs/next?wait=%d", wait), tok, nil)
}

func (a *agentEnv) device(id string) map[string]any {
	for _, it := range a.do(a.c, "GET", "/api/v1/admin/agent/devices", a.token, nil).Body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			return m
		}
	}
	a.t.Fatalf("device %s not listed", id)
	return nil
}

// D10-01: a registered agent is online; once revoked on the web its next call is 401; a code works once.
func TestD10_01_PairOnlineRevoke(t *testing.T) {
	a := newAgentEnv(t)
	p := a.do(a.c, "POST", "/api/v1/admin/agent/pairings", a.token, nil)
	code := p.Body["code"].(string)
	tok, id := "", ""
	r := a.do(a.client(), "POST", "/api/v1/agent/register", "", map[string]any{"pairing_code": code, "name": "KHOA-PC"})
	if r.Status != 201 || !strings.HasPrefix(r.Body["token"].(string), "agt_") {
		t.Fatalf("register: %d %v", r.Status, r.Body)
	}
	tok, id = r.Body["token"].(string), r.Body["device"].(map[string]any)["id"].(string)
	if again := a.do(a.client(), "POST", "/api/v1/agent/register", "", map[string]any{"pairing_code": code, "name": "X"}); again.Status != 400 || errCode(again) != "INVALID_PAIRING_CODE" {
		t.Fatalf("code reused: %d %v", again.Status, again.Body)
	}
	if d := a.device(id); d["online"] != true || d["name"] != "KHOA-PC" {
		t.Fatalf("device: %v", d)
	}
	if n := a.next(tok, 1); n.Status != 204 {
		t.Fatalf("idle poll: %d %v", n.Status, n.Body)
	}
	// The device token can do nothing on CEO routes.
	for _, p := range []string{"/api/v1/projects", "/api/v1/admin/agent/devices", "/api/v1/auth/me"} {
		if r := a.do(a.client(), "GET", p, tok, nil); r.Status != 401 {
			t.Fatalf("device token on %s: %d", p, r.Status)
		}
	}
	if r := a.do(a.c, "POST", "/api/v1/admin/agent/devices/"+id+"/revoke", a.token, nil); r.Status != 200 || r.Body["revoked_at"] == nil {
		t.Fatalf("revoke: %d %v", r.Status, r.Body)
	}
	if n := a.next(tok, 1); n.Status != 401 || errCode(n) != "DEVICE_UNAUTHORIZED" {
		t.Fatalf("revoked device polled: %d %v", n.Status, n.Body)
	}
	if d := a.device(id); d["online"] != false {
		t.Fatal("revoked device shown online")
	}
	if n := a.count(`SELECT count(*) FROM agent_audit WHERE device_id = $1 AND kind IN ('paired', 'revoked')`, id); n != 2 {
		t.Fatalf("audit rows: %d", n)
	}
}

// D10-02: the agent takes a test job and uploads a 12 MB file in parts; sha256 on the store matches.
func TestD10_02_MultipartUpload(t *testing.T) {
	a := newAgentEnv(t)
	tok, _ := a.pair("KHOA-PC")
	j := a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "test_upload", "input": map[string]any{"size_mb": 12}})
	if j.Status != 201 {
		t.Fatalf("create job: %d %v", j.Status, j.Body)
	}
	n := a.next(tok, 2)
	job := n.Body["job"].(map[string]any)
	jid := job["id"].(string)
	if n.Status != 200 || job["kind"] != "test_upload" || job["status"] != "running" {
		t.Fatalf("next: %d %v", n.Status, n.Body)
	}
	file := make([]byte, 12<<20)
	rand.Read(file)
	sum := sha256.Sum256(file)
	sha := hex.EncodeToString(sum[:])
	up := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid+"/uploads", tok, map[string]any{"file_name": "../../etc/test 12MB.bin", "size_bytes": len(file), "sha256": sha})
	if up.Status != 201 {
		t.Fatalf("start upload: %d %v", up.Status, up.Body)
	}
	key := up.Body["key"].(string)
	urls := up.Body["part_urls"].([]any)
	if key != "agent-tests/"+jid+"/test_12MB.bin" || len(urls) != 2 || up.Body["part_size"] != float64(8<<20) {
		t.Fatalf("ticket: %v (key must stay under the job prefix)", up.Body)
	}
	parts := []map[string]any{}
	for i, u := range urls {
		end := min((i+1)*(8<<20), len(file))
		parts = append(parts, map[string]any{"number": i + 1, "etag": a.store.put(u.(string), file[i*(8<<20):end])})
	}
	done := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid+"/uploads/"+up.Body["upload_id"].(string)+"/complete", tok, map[string]any{"parts": parts})
	if done.Status != 200 || done.Body["sha256"] != sha || done.Body["size_bytes"] != float64(12<<20) {
		t.Fatalf("complete: %d %v", done.Status, done.Body)
	}
	if res := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid+"/result", tok, map[string]any{"status": "done", "result": map[string]any{"key": key, "sha256": sha}}); res.Status != 200 {
		t.Fatalf("result: %d %v", res.Status, res.Body)
	}
	if g := a.do(a.c, "GET", "/api/v1/admin/agent/jobs/"+jid, a.token, nil); g.Body["status"] != "done" || g.Body["device_name"] != "KHOA-PC" {
		t.Fatalf("job on web: %v", g.Body)
	}
	// A wrong declared sha256 is caught when the server reads the object back.
	j2 := a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "test_upload", "input": map[string]any{"size_mb": 1}})
	_ = j2
	jid2 := a.next(tok, 2).Body["job"].(map[string]any)["id"].(string)
	small := []byte("hello agent")
	up2 := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid2+"/uploads", tok, map[string]any{"file_name": "x.bin", "size_bytes": len(small), "sha256": strings.Repeat("0", 64)})
	etag := a.store.put(up2.Body["part_urls"].([]any)[0].(string), small)
	bad := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid2+"/uploads/"+up2.Body["upload_id"].(string)+"/complete", tok, map[string]any{"parts": []map[string]any{{"number": 1, "etag": etag}}})
	if bad.Status != 409 || errCode(bad) != "SHA256_MISMATCH" {
		t.Fatalf("sha mismatch: %d %v", bad.Status, bad.Body)
	}
	// Another device cannot touch this job.
	other, _ := a.pair("OTHER-PC")
	if r := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+jid2+"/result", other, map[string]any{"status": "done"}); r.Status != 409 {
		t.Fatalf("foreign device result: %d", r.Status)
	}
}

// D10-03: a job asking to write into footage or outside the project folder is blocked; E6 audit line.
func TestD10_03_BlockedWriteAudited(t *testing.T) {
	a := newAgentEnv(t)
	tok, _ := a.pair("KHOA-PC")
	pid := a.create("Harbor Homes", "Flythrough")
	if _, err := a.d.DB.Exec(context.Background(), `UPDATE projects SET footage_path = 'D:\Clients\Harbor\raw' WHERE id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	if r := a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "write_file", "input": map[string]any{"path": "x"}}); r.Status != 400 {
		t.Fatalf("write_file without project: %d", r.Status)
	}
	j := a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "write_file", "project_id": pid,
		"input": map[string]any{"path": `D:\Clients\Harbor\raw\clip01_edit.mp4`, "content": "x"}})
	job := a.next(tok, 2).Body["job"].(map[string]any)
	if job["id"] != j.Body["id"] || job["footage_path"] != `D:\Clients\Harbor\raw` || job["project_code"] == nil {
		t.Fatalf("job for the agent: %v", job)
	}
	r := a.do(a.client(), "POST", "/api/v1/agent/jobs/"+job["id"].(string)+"/result", tok, map[string]any{"status": "blocked",
		"error": "PATH_BLOCKED", "blocked_path": `D:\Clients\Harbor\raw\clip01_edit.mp4`, "reason": "footage is read-only (BR-06)"})
	if r.Status != 200 || r.Body["job"].(map[string]any)["status"] != "blocked" {
		t.Fatalf("blocked result: %d %v", r.Status, r.Body)
	}
	found := false
	for _, it := range a.do(a.c, "GET", "/api/v1/admin/agent/audit", a.token, nil).Body["items"].([]any) {
		m := it.(map[string]any)
		found = found || (m["kind"] == "write_blocked" && strings.Contains(m["message"].(string), "clip01_edit.mp4") && m["device_name"] == "KHOA-PC")
	}
	if !found {
		t.Fatal("no E6 audit line")
	}
	if _, err := a.d.DB.Exec(context.Background(), `DELETE FROM agent_audit`); err == nil {
		t.Fatal("agent_audit must be append-only")
	}
}

// D10-04: with the agent off the job waits and the device shows offline; when it comes back it takes the job.
// A job held by an agent that died returns to the queue when its lease ends.
func TestD10_04_OfflineThenResume(t *testing.T) {
	a := newAgentEnv(t)
	tok, id := a.pair("KHOA-PC")
	if _, err := a.d.DB.Exec(context.Background(), `UPDATE agent_devices SET last_seen_at = NOW() - interval '5 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if d := a.device(id); d["online"] != false {
		t.Fatalf("silent device must be offline: %v", d)
	}
	j := a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "test_upload", "input": map[string]any{"size_mb": 1}})
	jid := j.Body["id"].(string)
	time.Sleep(1200 * time.Millisecond)
	if g := a.do(a.c, "GET", "/api/v1/admin/agent/jobs/"+jid, a.token, nil); g.Body["status"] != "queued" {
		t.Fatalf("job must wait while the agent is off: %v", g.Body)
	}
	got := a.next(tok, 2)
	if got.Status != 200 || got.Body["job"].(map[string]any)["id"] != jid || a.device(id)["online"] != true {
		t.Fatalf("agent back: %d %v", got.Status, got.Body)
	}
	// Agent dies mid-job: lease expires, job is handed out again.
	if _, err := a.d.DB.Exec(context.Background(), `UPDATE agent_jobs SET lease_until = NOW() - interval '1 second' WHERE id = $1`, jid); err != nil {
		t.Fatal(err)
	}
	again := a.next(tok, 2)
	if again.Status != 200 || again.Body["job"].(map[string]any)["id"] != jid || again.Body["job"].(map[string]any)["attempts"] != float64(2) {
		t.Fatalf("re-delivery after lease: %d %v", again.Status, again.Body)
	}
	// Long-poll: a job created while the agent waits is delivered within the same request.
	go func() {
		time.Sleep(700 * time.Millisecond)
		a.do(a.c, "POST", "/api/v1/admin/agent/jobs", a.token, map[string]any{"kind": "test_upload", "input": map[string]any{"size_mb": 2}})
	}()
	start := time.Now()
	lp := a.next(tok, 5)
	if lp.Status != 200 || time.Since(start) > 4*time.Second {
		t.Fatalf("long-poll: %d after %v", lp.Status, time.Since(start))
	}
}

var _ = http.StatusOK
