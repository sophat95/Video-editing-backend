package lead

import (
	"context"
	"sort"
)

// Presented returns the Gate 1 jobs in rank order.
func Presented(out []Outcome) []Outcome {
	p := []Outcome{}
	for _, o := range out {
		if o.Rank > 0 {
			p = append(p, o)
		}
	}
	sort.Slice(p, func(a, b int) bool { return p[a].Rank < p[b].Rank })
	return p
}

// Outcome is one job after the rules ran. Reject == "" and Rank > 0 means it is presented at Gate 1.
type Outcome struct {
	Raw
	Reject      string
	Suspicious  string
	Fingerprint string
	Scored
	Rank int
}

// Evaluate runs steps 3-10 of QT-02 §4 in order: [For Hire], duplicates, budget threshold, niche + score,
// top 5. seen reports a job already stored by an earlier scan (BR-06) or the same job on another source.
func Evaluate(ctx context.Context, raws []Raw, seen func(Raw, string) bool, sc Scorer) ([]Outcome, error) {
	out := make([]Outcome, len(raws))
	batch := map[string]bool{}
	var toScore []int
	for i, r := range raws {
		if r.Budget == nil { // a free-text post ("$900 per video") still has a budget (Reddit, pasted jobs)
			r.Budget, r.BudgetType = ParseBudget(r.Title + " " + r.Description)
			raws[i] = r
		}
		o := Outcome{Raw: r, Fingerprint: Fingerprint(r.Title), Suspicious: Suspicious(r.Title + "\n" + r.Description)}
		key := r.Source + "\x00" + r.ExternalID
		switch {
		case IsForHire(r):
			o.Reject = ForHire
		case batch[key] || batch["fp\x00"+o.Fingerprint] || seen(r, o.Fingerprint):
			o.Reject = Duplicate
		case BelowMin(r.Budget, r.BudgetType):
			o.Reject = BelowThreshold
		default:
			toScore = append(toScore, i)
		}
		batch[key] = true
		if o.Reject != ForHire && o.Fingerprint != "" {
			batch["fp\x00"+o.Fingerprint] = true
		}
		out[i] = o
	}
	jobs := make([]Raw, len(toScore))
	for k, i := range toScore {
		jobs[k] = raws[i]
	}
	scored, err := sc.Score(ctx, jobs)
	if err != nil {
		return nil, err
	}
	var kept []int
	for k, i := range toScore {
		out[i].Scored = scored[k]
		if scored[k].Niche == "" {
			out[i].Reject = WrongNiche
			continue
		}
		kept = append(kept, i)
	}
	sort.SliceStable(kept, func(a, b int) bool { return out[kept[a]].Score > out[kept[b]].Score })
	for n, i := range kept {
		if n < MaxPresented {
			out[i].Rank = n + 1
		} else {
			out[i].Reject = NotTop
		}
	}
	return out, nil
}

// Counts returns the "đã loại" numbers per reason.
func Counts(out []Outcome) map[string]int {
	c := map[string]int{}
	for _, o := range out {
		if o.Reject != "" {
			c[o.Reject]++
		}
	}
	return c
}
