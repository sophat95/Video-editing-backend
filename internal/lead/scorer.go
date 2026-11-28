package lead

import (
	"context"
	"fmt"
	"strings"
)

// Niches is BR-02: exactly these four. A job matching none of them is dropped (GD-03).
var Niches = []string{"UI Motion", "VFX / Blender 3D", "Real Estate", "Talking Head"}

// Scored is what the scorer returns per job (QT-02 §15: {ngach, diem, uy_tin, ly_do}).
type Scored struct {
	Niche       string // "" = matches none of the 4 niches
	Score       int    // 0-100
	Credibility string // "$12k chi tiêu, 4.9★" or "chưa rõ"
	Reason      string
}

// Scorer is the AI step (steps 8-10). RuleScorer runs without an AI key; a GPT-4o scorer plugs in behind the
// same interface once the OpenAI key exists (roadmap 2.3). Scorers only read the job: they never act on it.
type Scorer interface {
	Name() string
	Score(ctx context.Context, jobs []Raw) ([]Scored, error)
}

var nicheWords = map[string][]string{
	"UI Motion":        {"ui motion", "ui animation", "app promo", "app demo", "saas", "product video", "product demo", "explainer", "motion graphic", "motion design", "after effects", "launch video", "kinetic", "lottie", "promo video"},
	"VFX / Blender 3D": {"blender", "3d", "vfx", "cgi", "visual effect", "compositing", "product render", "cinema 4d", "c4d", "houdini", "simulation"},
	"Real Estate":      {"real estate", "property", "listing", "realtor", "walkthrough", "flythrough", "fly-through", "drone tour", "home tour", "apartment", "airbnb"},
	"Talking Head":     {"talking head", "podcast", "youtube", "interview", "vlog", "course video", "reels", "shorts", "tiktok", "coach", "webinar", "testimonial"},
}

// Q-02 is not answered yet: default weights budget 40, niche fit 35, client credibility 25.
// A job without a budget gets 10 budget points, 15 below the 25 a mid budget earns (GD-02).
const (
	weightBudget      = 40
	weightFit         = 35
	weightCredibility = 25
	unknownBudgetPts  = 10
	unknownCredPts    = 10
)

type RuleScorer struct{}

func (RuleScorer) Name() string { return "rule" }

func (RuleScorer) Score(_ context.Context, jobs []Raw) ([]Scored, error) {
	out := make([]Scored, len(jobs))
	for i, j := range jobs {
		out[i] = ruleScore(j)
	}
	return out, nil
}

func ClassifyNiche(text string) (string, int) {
	t := strings.ToLower(text)
	best, hits := "", 0
	for _, n := range Niches {
		c := 0
		for _, w := range nicheWords[n] {
			if strings.Contains(t, w) {
				c++
			}
		}
		if c > hits {
			best, hits = n, c
		}
	}
	return best, hits
}

func budgetPoints(budget *float64, budgetType string) int {
	if budget == nil {
		return unknownBudgetPts
	}
	lo, hi := float64(MinPerVideoUSD), 1000.0
	if budgetType == "hour" {
		lo, hi = MinPerHourUSD, 75
	}
	f := (*budget - lo) / (hi - lo)
	f = max(0, min(1, f))
	return 10 + int(f*float64(weightBudget-10)+0.5)
}

// Credibility uses spend history and rating when the source has them; otherwise "chưa rõ" (step 9).
func Credibility(spend, rating *float64) (string, int) {
	if spend == nil && rating == nil {
		return "chưa rõ", unknownCredPts
	}
	parts := []string{}
	pts := 0
	if spend != nil {
		parts = append(parts, compactUSD(*spend)+" chi tiêu")
		switch {
		case *spend >= 10000:
			pts += 15
		case *spend >= 1000:
			pts += 10
		case *spend > 0:
			pts += 5
		}
	}
	if rating != nil {
		parts = append(parts, fmt.Sprintf("%.1f★", *rating))
		switch {
		case *rating >= 4.7:
			pts += 10
		case *rating >= 4.0:
			pts += 6
		default:
			pts += 2
		}
	}
	if spend == nil || rating == nil {
		pts = pts * weightCredibility / 15 // one signal only: scale it to the full weight, capped below
	}
	return strings.Join(parts, ", "), min(pts, weightCredibility)
}

func compactUSD(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("$%gk", float64(int(v/100))/10)
	}
	return USD(v)
}

func ruleScore(j Raw) Scored {
	niche, hits := ClassifyNiche(j.Title + "\n" + j.Description)
	if niche == "" {
		return Scored{Reason: "không khớp ngách nào"}
	}
	fit := weightFit * min(100, 55+15*hits) / 100
	cred, credPts := Credibility(j.ClientSpend, j.Rating)
	bp := budgetPoints(j.Budget, j.BudgetType)
	reason := fmt.Sprintf("ngân sách %d/%d, khớp ngách %d/%d, uy tín %d/%d", bp, weightBudget, fit, weightFit, credPts, weightCredibility)
	return Scored{Niche: niche, Score: min(100, bp+fit+credPts), Credibility: cred, Reason: reason}
}
