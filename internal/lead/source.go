package lead

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Source is one lead source (step 2-5). Fetch returns jobs posted after since. Sources only read: no
// source has a method that posts, applies or messages anyone (BR-07, D4-03).
type Source interface {
	Name() string // reddit | freelancer
	Fetch(ctx context.Context, since time.Time) ([]Raw, error)
}

// OpenChecker is optional: a source that can tell whether a job is still open (E6) implements it.
type OpenChecker interface {
	StillOpen(ctx context.Context, externalID string) (bool, error)
}

var SourceLabels = map[string]string{"reddit": "Reddit", "freelancer": "Freelancer.com", "upwork": "Upwork (dán tay)"}

//go:embed fixtures/leads.json
var fixtureJSON []byte

// Fixture serves the embedded test jobs of one source, so scans run end to end without API keys.
// Fail simulates a broken source (E5, D4-04).
type Fixture struct {
	Source string
	Fail   bool
	Items  []Raw // nil = the embedded file
}

func (f Fixture) Name() string { return f.Source }

func (f Fixture) all() ([]Raw, error) {
	if f.Items != nil {
		return f.Items, nil
	}
	var items []Raw
	if err := json.Unmarshal(fixtureJSON, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (f Fixture) Fetch(_ context.Context, _ time.Time) ([]Raw, error) {
	if f.Fail {
		return nil, fmt.Errorf("%s: 503 Service Unavailable (mô phỏng)", f.Source)
	}
	items, err := f.all()
	if err != nil {
		return nil, err
	}
	out := []Raw{}
	for _, r := range items {
		if r.Source == f.Source {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f Fixture) StillOpen(_ context.Context, id string) (bool, error) {
	items, err := f.all()
	if err != nil {
		return false, err
	}
	for _, r := range items {
		if r.Source == f.Source && r.ExternalID == id {
			return !r.Closed, nil
		}
	}
	return true, nil
}

var ErrNoCredentials = errors.New("chưa cấu hình khóa API")
