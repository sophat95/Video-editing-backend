//go:build integration

package server

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
)

// D16-04: the network drops after "Duyệt"; the app sends the same request again with the same Idempotency-Key.
// Only one decision is recorded and the retry gets the first answer.
func TestD16_04_IdempotentDecision(t *testing.T) {
	w := newCEO(t)
	id := w.create(uniq("Idem"), "Teaser")
	w.drain()
	key := "mob-" + uuid.NewString()
	path := fmt.Sprintf("/api/v1/projects/%s/gates/1/decision", id)
	first := w.do(w.c, "POST", path, w.token, opt(0), "Idempotency-Key", key)
	again := w.do(w.c, "POST", path, w.token, opt(0), "Idempotency-Key", key)
	if first.Status != 200 || again.Status != 200 || fmt.Sprint(first.Body) != fmt.Sprint(again.Body) {
		t.Fatalf("first %d %v / again %d %v", first.Status, first.Body, again.Status, again.Body)
	}
	if n := w.count(`SELECT count(*) FROM gate_decisions WHERE project_id = $1 AND gate = 1`, id); n != 1 {
		t.Fatalf("decisions: %d", n)
	}
	// Without the key a second press is refused by the gate machine (409, not replayed).
	if r := w.do(w.c, "POST", path, w.token, opt(0)); r.Status != 409 {
		t.Fatalf("no key: %d %v", r.Status, r.Body)
	}
	// Same key on another path, and a malformed key, are refused.
	if r := w.do(w.c, "POST", "/api/v1/projects/"+id+"/cancel", w.token, nil, "Idempotency-Key", key); r.Status != 400 || errCode(r) != "INVALID_IDEMPOTENCY_KEY" {
		t.Fatalf("other path: %d %v", r.Status, r.Body)
	}
	if r := w.do(w.c, "POST", "/api/v1/projects/"+id+"/cancel", w.token, nil, "Idempotency-Key", "x"); r.Status != 400 {
		t.Fatalf("bad key: %d", r.Status)
	}
}
