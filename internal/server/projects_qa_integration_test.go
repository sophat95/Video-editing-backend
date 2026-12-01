//go:build integration

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/jobs"
	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// raw sends a literal body and never calls t.Fatal, so it is safe inside goroutines.
func (w *ceo) raw(method, path, token, body string) (int, map[string]any, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, w.srv.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out, nil
}

func rawCode(b map[string]any) string {
	if e, ok := b["error"].(map[string]any); ok {
		return fmt.Sprint(e["code"])
	}
	return ""
}

func uniq(name string) string { return name + " " + uuid.NewString()[:8] }

// QA-1: 10 identical decisions in parallel → one 200, nine 409, one decision row, one queued job (BR-04).
// Two parallel cancels → one closed event.
func TestQA1_ConcurrentDecisionsAndCancels(t *testing.T) {
	w := newCEO(t)
	id := w.create(uniq("Race"), "Parallel approve")
	w.drain()
	var wg sync.WaitGroup
	codes := make([]int, 10)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _, _ = w.raw("POST", "/api/v1/projects/"+id+"/gates/1/decision", w.token, `{"action":"select_option","option_index":0}`)
		}(i)
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case 409:
			conflict++
		}
	}
	if ok != 1 || conflict != 9 {
		t.Fatalf("want 1x200 + 9x409, got %v", codes)
	}
	if n := w.count(`SELECT count(*) FROM gate_decisions WHERE project_id = $1`, id); n != 1 {
		t.Fatalf("decision rows: %d", n)
	}
	if n := w.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND kind = 'skill_02'`, id); n != 1 {
		t.Fatalf("skill_02 jobs: %d", n)
	}

	id2 := w.create(uniq("RaceCancel"), "Parallel cancel")
	w.drain()
	codes = make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _, _ = w.raw("POST", "/api/v1/projects/"+id2+"/cancel", w.token, `{"reason":"race"}`)
		}(i)
	}
	wg.Wait()
	if !(codes[0] == 200 && codes[1] == 409 || codes[0] == 409 && codes[1] == 200) {
		t.Fatalf("parallel cancels: %v", codes)
	}
	if n := w.count(`SELECT count(*) FROM project_events WHERE project_id = $1 AND kind = 'cancelled'`, id2); n != 1 {
		t.Fatalf("cancelled events: %d", n)
	}
}

// QA-2: two runners draining concurrently never run the same job twice.
func TestQA2_ConcurrentRunners(t *testing.T) {
	w := newCEO(t)
	w.drain()
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = w.create(uniq(fmt.Sprintf("Outbox%02d", i)), "Concurrent drain")
	}
	var mu sync.Mutex
	runs := map[string]int{}
	counting := func(kind string, in skills.Input) (skills.Report, []skills.Usage, error) {
		mu.Lock()
		runs[in.Code+"/"+kind+fmt.Sprint(in.Attempt)]++
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		return skills.Run(kind, in)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := jobs.Runner{DB: w.d.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Run: counting}
			_, errs[i] = r.Drain(context.Background())
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("drain errors: %v", errs)
	}
	for k, n := range runs {
		if n != 1 {
			t.Fatalf("%s ran %d times", k, n)
		}
	}
	for _, id := range ids {
		if n := w.count(`SELECT count(*) FROM gate_reports WHERE project_id = $1`, id); n != 1 {
			t.Fatalf("project %s has %d reports", id, n)
		}
		if n := w.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND status = 'done'`, id); n != 1 {
			t.Fatalf("project %s done jobs %d", id, n)
		}
	}
	if n := w.count(`SELECT count(*) FROM (SELECT job_id, step FROM ai_usage WHERE job_id IS NOT NULL AND project_id::text = ANY($1)
		GROUP BY job_id, step HAVING count(*) > 1) d`, ids); n != 0 {
		t.Fatalf("%d jobs with duplicate ai_usage", n)
	}
}

// QA-3: hostile or malformed input is refused with 4xx, never 500.
func TestQA3_InputSafety(t *testing.T) {
	w := newCEO(t)
	tok := w.token
	if c, b, _ := w.raw("GET", "/api/v1/projects/not-a-uuid", tok, ""); c != 404 || rawCode(b) != "PROJECT_NOT_FOUND" {
		t.Fatalf("non-uuid: %d %v", c, b)
	}
	for _, p := range []string{"/events", "/ai-usage", "/gates/1"} {
		if c, b, _ := w.raw("GET", "/api/v1/projects/not-a-uuid"+p, tok, ""); c != 404 {
			t.Fatalf("non-uuid %s: %d %v", p, c, b)
		}
	}
	if c, b, _ := w.raw("GET", "/api/v1/projects/"+uuid.NewString(), tok, ""); c != 404 || rawCode(b) != "PROJECT_NOT_FOUND" {
		t.Fatalf("unknown uuid: %d %v", c, b)
	}
	if c, b, _ := w.raw("GET", "/api/v1/projects?status=all'%3B%20DROP%20TABLE%20projects%3B--", tok, ""); c != 200 || b["items"] == nil {
		t.Fatalf("sql-looking status: %d %v", c, b)
	}

	id := w.create(uniq("Inputs"), "Input checks")
	w.drain()
	dec := "/api/v1/projects/" + id + "/gates/1/decision"
	note3000, _ := json.Marshal(map[string]any{"action": "request_changes", "note": strings.Repeat("a", 3000)})
	cases := []struct {
		body string
		want int
	}{
		{string(note3000), 400},
		{`{"action":"select_option","option_index":-1}`, 400},
		{`{"action":"select_option","option_index":2147483648000}`, 400},
		{`{"action":"select_option","option_index":1e30}`, 400},
		{`{"action":"select_option","option_index":"0"}`, 400},
		{`{"action":123}`, 400},
		{`{"action":"request_changes","note":["x"]}`, 400},
		{`{"action":"request_changes","note":"a\u0000b"}`, 400},
		{`{`, 400},
		{`[]`, 400},
	}
	for _, tc := range cases {
		if c, b, _ := w.raw("POST", dec, tok, tc.body); c != tc.want {
			t.Fatalf("decision %s: %d %v", tc.body, c, b)
		}
	}
	if c, b, _ := w.raw("POST", "/api/v1/projects/"+id+"/gates/abc/decision", tok, `{"action":"approve"}`); c >= 500 {
		t.Fatalf("gate abc: %d %v", c, b)
	}
	if c, b, _ := w.raw("POST", "/api/v1/projects/"+id+"/gates/99999999999999999999/decision", tok, `{"action":"approve"}`); c >= 500 {
		t.Fatalf("huge gate: %d %v", c, b)
	}
	if c, b, _ := w.raw("GET", "/api/v1/projects/"+id+"/gates/99999999999999999999", tok, ""); c != 404 {
		t.Fatalf("huge gate report: %d %v", c, b)
	}

	for _, body := range []string{
		`{"client":1,"niche":"UI Motion","job":"x"}`,
		`{"client":"A","niche":"UI Motion","job":"x","budget_usd":"x"}`,
		`{"client":"A","niche":"UI Motion","job":"x","budget_usd":1e12}`,
		`{"client":"A\u0000B","niche":"UI Motion","job":"x"}`,
		`{"client":"A","niche":"UI Motion","job":"x\u0000"}`,
		`{"client":"A","niche":"'; DROP TABLE projects;--","job":"x"}`,
		`not json`,
	} {
		if c, b, _ := w.raw("POST", "/api/v1/projects", tok, body); c != 400 {
			t.Fatalf("create %s: %d %v", body, c, b)
		}
	}

	if c, b, _ := w.raw("POST", "/api/v1/projects/"+id+"/cancel", tok, `{"reason":123}`); c != 400 || w.status(id) != "g1" {
		t.Fatalf("cancel with wrong type: %d %v status=%s", c, b, w.status(id))
	}
	if c, b, _ := w.raw("POST", "/api/v1/projects/"+id+"/cancel", tok, `{"reason":"x\u0000y"}`); c != 400 || w.status(id) != "g1" {
		t.Fatalf("cancel with NUL: %d %v", c, b)
	}
	if c, b, _ := w.raw("POST", "/api/v1/projects/"+id+"/cancel", tok, `{"reason":"`+strings.Repeat("r", 600)+`"}`); c != 400 {
		t.Fatalf("long reason: %d %v", c, b)
	}

	w.decide(id, 1, opt(0))
	w.drain()
	w.decide(id, 2, opt(0))
	cr := "/api/v1/projects/" + id + "/client-response"
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"answer":"agree","footage_path":"/mnt/a/../../etc"}`, 422},
		{`{"answer":"agree","footage_path":"raw/footage"}`, 422},
		{`{"answer":"agree","footage_path":"/mnt/a\u0000b"}`, 422},
		{`{"answer":"agree","footage_path":"C:\\ok","reference_path":"..\\x"}`, 422},
		{`{"answer":true}`, 400},
		{`{"answer":"agree","footage_path":"/mnt/x","client_specs":"9:16"}`, 400},
		{`{"answer":"agree","footage_path":"/mnt/x","client_specs":{"ratio":"9:16\u0000"}}`, 400},
	} {
		if c, b, _ := w.raw("POST", cr, tok, tc.body); c != tc.want {
			t.Fatalf("client-response %s: %d %v", tc.body, c, b)
		}
	}
	if w.status(id) != "client" {
		t.Fatal("bad client responses changed the project")
	}
}

// QA-4: every project endpoint needs a token (401) and an MFA session (403).
func TestQA4_EndpointsNeedMFASession(t *testing.T) {
	w := newCEO(t)
	id := w.create(uniq("Authz"), "Auth matrix")
	sig := auth.Signer{Secret: w.d.Cfg.JWTSecret, Issuer: w.d.Cfg.AppURL, TTL: 15 * time.Minute}
	var uid uuid.UUID
	_ = w.d.DB.QueryRow(context.Background(), `SELECT id FROM users LIMIT 1`).Scan(&uid)
	noMFA, _, _ := sig.Issue(uid, 0, time.Now(), false, time.Now())
	eps := [][2]string{
		{"GET", "/api/v1/projects"}, {"POST", "/api/v1/projects"}, {"GET", "/api/v1/projects/" + id},
		{"GET", "/api/v1/projects/" + id + "/gates/1"}, {"GET", "/api/v1/projects/" + id + "/events"},
		{"GET", "/api/v1/projects/" + id + "/ai-usage"}, {"POST", "/api/v1/projects/" + id + "/gates/1/decision"},
		{"POST", "/api/v1/projects/" + id + "/client-response"}, {"POST", "/api/v1/projects/" + id + "/cancel"},
	}
	for _, ep := range eps {
		if c, b, _ := w.raw(ep[0], ep[1], "", `{}`); c != 401 {
			t.Fatalf("%s %s no token: %d %v", ep[0], ep[1], c, b)
		}
		if c, b, _ := w.raw(ep[0], ep[1], "garbage.token.value", `{}`); c != 401 {
			t.Fatalf("%s %s bad token: %d %v", ep[0], ep[1], c, b)
		}
		if c, b, _ := w.raw(ep[0], ep[1], noMFA, `{}`); c != 403 {
			t.Fatalf("%s %s non-MFA: %d %v", ep[0], ep[1], c, b)
		}
	}
	if w.status(id) != "g1" {
		t.Fatal("unauthenticated calls changed the project")
	}
}

// QA-5: list with 1,000 projects < 300 ms; events with 200 rows < 100 ms.
func TestQA5_Performance(t *testing.T) {
	w := newCEO(t)
	ctx := context.Background()
	prefix := "QAPERF_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	t.Cleanup(func() {
		_, _ = w.d.DB.Exec(ctx, `DELETE FROM jobs WHERE project_id IN (SELECT id FROM projects WHERE code LIKE $1)`, prefix+"%")
		_, _ = w.d.DB.Exec(ctx, `DELETE FROM projects WHERE code LIKE $1`, prefix+"%")
	})
	if _, err := w.d.DB.Exec(ctx, `INSERT INTO projects (code, client, niche, job, budget_usd, status, updated_at)
		SELECT $1 || '_' || n, 'Perf ' || n, 'UI Motion', 'Bulk job', 1000,
			(ARRAY['g1','g2','client','g3','g4','building','g5','g6','done','closed'])[1 + n % 10], NOW() - n * interval '1 minute'
		FROM generate_series(1, 1000) n`, prefix); err != nil {
		t.Fatal(err)
	}
	if _, err := w.d.DB.Exec(ctx, `INSERT INTO gate_reports (project_id, gate, attempt, payload)
		SELECT id, g, a, '{"option_count":3}' FROM projects, generate_series(1, 3) g, generate_series(1, 2) a WHERE code LIKE $1`, prefix+"%"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.d.DB.Exec(ctx, `INSERT INTO jobs (project_id, kind, status) SELECT id, 'skill_01', 'done' FROM projects WHERE code LIKE $1`, prefix+"%"); err != nil {
		t.Fatal(err)
	}
	_, _ = w.d.DB.Exec(ctx, `ANALYZE projects; ANALYZE gate_reports; ANALYZE jobs`)
	measure := func(path string) time.Duration {
		w.raw("GET", path, w.token, "") // warm-up
		best := time.Hour
		var worst time.Duration
		for i := 0; i < 5; i++ {
			start := time.Now()
			c, b, err := w.raw("GET", path, w.token, "")
			d := time.Since(start)
			if err != nil || c != 200 {
				t.Fatalf("%s: %d %v %v", path, c, b, err)
			}
			if d < best {
				best = d
			}
			if d > worst {
				worst = d
			}
		}
		t.Logf("%s best=%v worst=%v", path, best, worst)
		return worst
	}
	if d := measure("/api/v1/projects?status=all"); d > 300*time.Millisecond {
		t.Fatalf("list too slow: %v", d)
	}
	if d := measure("/api/v1/projects?status=open"); d > 300*time.Millisecond {
		t.Fatalf("open list too slow: %v", d)
	}

	id := w.create(uniq("Events"), "200 events")
	if _, err := w.d.DB.Exec(ctx, `INSERT INTO project_events (project_id, kind, actor, message, detail)
		SELECT $1, 'report', 'worker', 'Sự kiện số ' || n, jsonb_build_object('n', n) FROM generate_series(1, 200) n`, id); err != nil {
		t.Fatal(err)
	}
	if d := measure("/api/v1/projects/" + id + "/events"); d > 100*time.Millisecond {
		t.Fatalf("events too slow: %v", d)
	}
}

// QA-6a: a job whose project was closed after queueing is rejected, not run.
func TestQA6_ClosedAfterQueueIsRejected(t *testing.T) {
	w := newCEO(t)
	w.drain()
	id := w.create(uniq("Closed"), "Closed before worker")
	if _, err := w.d.DB.Exec(context.Background(), `UPDATE projects SET status = 'closed' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	w.drain()
	if n := w.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND status = 'rejected'`, id); n != 1 {
		t.Fatalf("job not rejected: %d", n)
	}
	if n := w.count(`SELECT count(*) FROM gate_reports WHERE project_id = $1`, id); n != 0 {
		t.Fatal("closed project got a report")
	}
}

// QA-6b regression: cancel while a worker has already picked the job but not yet locked the project.
// The worker locks job → project, cancel locked project → jobs: that order used to deadlock (40P01 → 500).
func TestQA6_CancelWhileWorkerHoldsJob(t *testing.T) {
	w := newCEO(t)
	ctx := context.Background()
	w.drain()
	id := w.create(uniq("Deadlock"), "Cancel during pick")
	tx, err := w.d.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var jobID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM jobs WHERE project_id = $1 AND status = 'queued' FOR UPDATE`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		c, _, _ := w.raw("POST", "/api/v1/projects/"+id+"/cancel", w.token, `{"reason":"race"}`)
		done <- c
	}()
	time.Sleep(300 * time.Millisecond)
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var st string
	if err := tx.QueryRow(lctx, `SELECT status FROM projects WHERE id = $1 FOR UPDATE`, id).Scan(&st); err != nil {
		t.Fatalf("worker side lost the lock race: %v", err)
	}
	if st != "closed" {
		t.Fatalf("worker saw status %s, want closed", st)
	}
	_ = tx.Rollback(ctx)
	if c := <-done; c != 200 {
		t.Fatalf("cancel: %d", c)
	}
	w.drain()
	if n := w.count(`SELECT count(*) FROM jobs WHERE id = $1 AND status = 'rejected'`, jobID); n != 1 {
		t.Fatal("job picked before cancel must be rejected by the worker")
	}
}

// QA-6c regression: a job that fails inside its transaction (DB error or panic) is marked failed and does not
// block the queue head; nothing is left 'queued' forever or 'running'.
func TestQA6_PoisonJobDoesNotBlockQueue(t *testing.T) {
	w := newCEO(t)
	ctx := context.Background()
	w.drain()
	dup := w.create(uniq("Poison"), "Duplicate report")
	w.drain()
	var poison uuid.UUID
	if err := w.d.DB.QueryRow(ctx, `INSERT INTO jobs (project_id, kind) VALUES ($1, 'skill_01') RETURNING id`, dup).Scan(&poison); err != nil {
		t.Fatal(err)
	}
	panicky := w.create(uniq("Panic"), "Runner panics")
	after := w.create(uniq("After"), "Queued behind poison")
	var code string
	_ = w.d.DB.QueryRow(ctx, `SELECT code FROM projects WHERE id = $1`, panicky).Scan(&code)
	r := jobs.Runner{DB: w.d.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Run: func(kind string, in skills.Input) (skills.Report, []skills.Usage, error) {
		if in.Code == code {
			panic("boom")
		}
		return skills.Run(kind, in)
	}}
	if _, err := r.Drain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM jobs WHERE id = $1 AND status = 'failed' AND error IS NOT NULL`, poison); n != 1 {
		t.Fatal("poison job must be marked failed")
	}
	if n := w.count(`SELECT count(*) FROM jobs WHERE project_id = $1 AND status = 'failed'`, panicky); n != 1 {
		t.Fatal("panicking job must be marked failed")
	}
	if w.status(after) != "g1" || w.count(`SELECT count(*) FROM gate_reports WHERE project_id = $1`, after) != 1 {
		t.Fatal("job behind the poison job did not run")
	}
	if n := w.count(`SELECT count(*) FROM jobs WHERE status IN ('queued', 'running')`); n != 0 {
		t.Fatalf("%d jobs left queued/running", n)
	}
	if n := w.count(`SELECT count(*) FROM project_events WHERE project_id = $1 AND kind = 'job_error'`, dup); n != 1 {
		t.Fatal("poison job failure not logged")
	}
}
