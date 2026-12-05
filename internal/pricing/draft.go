package pricing

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// PricePlaceholder is replaced by the chosen package price when the CEO selects it at Gate 2.
const PricePlaceholder = "{{PRICE}}"

type DraftInput struct {
	Client, Niche, Job, Problem string
	Links                       []string
	StandardDays                int
	FreeRevisions               int
	RevisionFee                 float64
	ChangeNote                  string
	Attempt                     int
}

// Drafter writes the proposal draft (step 9). TemplateDrafter needs no AI key; the Claude drafter plugs in
// behind the same interface in M5.3. A draft is only text for the CEO: nothing here can send it (BR-07).
type Drafter interface {
	Draft(ctx context.Context, in DraftInput) (string, []skills.Usage, error)
}

var approach = map[string]string{
	"UI Motion":        "open on the one result your users care about, then walk through the product with clean UI motion and kinetic type, cut to your music",
	"Real Estate":      "cinematic flythrough pacing, daylight-balanced interiors and a clear title card for each space, so buyers know the layout before the visit",
	"VFX / Blender 3D": "build the shot in Blender, then composite light, particles and grade so the product reads as real at first glance",
	"Talking Head":     "tight cuts on every pause, captions and b-roll on the key lines, so each clip holds attention to the end",
}

var sentenceEnd = regexp.MustCompile(`[.!?\n]`)

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if loc := sentenceEnd.FindStringIndex(s); loc != nil {
		s = s[:loc[0]]
	}
	if r := []rune(s); len(r) > 140 {
		s = string(r[:140])
	}
	return strings.TrimSpace(s)
}

// TemplateDrafter writes a short English draft (build-plan default for QT-03 Q-03: English, at most 200 words).
type TemplateDrafter struct{}

func (TemplateDrafter) Draft(_ context.Context, in DraftInput) (string, []skills.Usage, error) {
	if strings.Contains(in.Job, "[mô phỏng lỗi AI]") { // same switch as the fake Skills: simulates E7
		return "", []skills.Usage{{Provider: "fake", Model: "template", Step: "draft_proposal"}}, skills.ErrAI
	}
	problem := firstSentence(in.Problem)
	if problem == "" {
		problem = in.Job
	}
	links := "[thiếu link portfolio - sếp thêm giúp em]"
	if len(in.Links) > 0 {
		links = strings.Join(in.Links, "\n")
	}
	how := approach[in.Niche]
	if how == "" {
		how = "a clear structure, clean edit and a first cut you can react to early"
	}
	first := max(1, in.StandardDays-2)
	var b strings.Builder
	fmt.Fprintf(&b, "Hi %s,\n\n", in.Client)
	fmt.Fprintf(&b, "You need %q. The part that matters most: %s.\n\n", in.Job, strings.TrimSuffix(problem, "."))
	fmt.Fprintf(&b, "How I would do it: %s.\n\n", how)
	fmt.Fprintf(&b, "Timeline: first cut in %d days, final in %d days. %d rounds of revisions are included, then $%g per round.\n", first, in.StandardDays, in.FreeRevisions, in.RevisionFee)
	fmt.Fprintf(&b, "Price: %s\n\n", PricePlaceholder)
	fmt.Fprintf(&b, "Recent work in this style:\n%s\n\nBest regards,", links)
	return b.String(), nil, nil
}
