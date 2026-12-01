// Package assets is Skill 04 (QT-05): from the direction the CEO picked at Gate 3, the server writes a search brief,
// the editing-PC agent searches its own 4TB index (SQLite on the PC), copies music / SFX / templates into the
// project's 02_assets without touching the library, cuts 30 s MP3 previews, and Gate 4 presents the list with a
// player. Figma frames (UI Motion only, BR-05) are resolved by the worker with the server-side token.
package assets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/direction"
)

// Chosen is the Gate 3 direction Skill 04 works from (Skill 03 report data + the CEO's option).
type Chosen struct {
	Title    string `json:"title"`
	Lesson   string `json:"lesson"`
	Software string `json:"software"`
	Flow     string `json:"flow"`
	BPM      int    `json:"bpm"`
	Mood     string `json:"mood"`
}

// Brief is the agent job input for gather_assets.
type Brief struct {
	Niche      string        `json:"niche"`
	Flow       string        `json:"flow"`
	Software   string        `json:"software"`
	Music      MusicBrief    `json:"music"`
	SFX        SFXBrief      `json:"sfx"`
	Templates  TemplateBrief `json:"templates"`
	AEScripts  ScriptBrief   `json:"aescripts"`
	Thumbnail  bool          `json:"thumbnail"` // copy a .psd/.ai template for the 2 thumbnails of Skill 05
	Figma      []FigmaExport `json:"figma"`
	Exclude    []string      `json:"exclude"` // library paths picked in an earlier attempt ("đổi tài nguyên")
	ChangeNote string        `json:"change_note,omitempty"`
}

type MusicBrief struct {
	BPM        int    `json:"bpm"`
	Mood       string `json:"mood"`
	Tolerance  int    `json:"tolerance"` // GD-01: ±5 BPM
	Count      int    `json:"count"`     // BR-01: 3
	PreviewSec int    `json:"preview_sec"`
}

type SFXBrief struct {
	Categories  []string `json:"categories"`
	PerCategory int      `json:"per_category"`
}

type TemplateBrief struct {
	Exts  []string `json:"exts"`
	Tags  []string `json:"tags"` // folder / file name words that mark the niche
	Count int      `json:"count"`
}

type ScriptBrief struct {
	Groups []string `json:"groups"`
}

// QT-05 §10 groups: Easing/Keyframe, 3D/Camera, Text/Typography, Glow/VFX, Tracking, UI Motion.
var nicheScriptGroups = map[string][]string{
	"UI Motion":        {"Easing/Keyframe", "UI Motion", "Text/Typography"},
	"VFX / Blender 3D": {"3D/Camera", "Glow/VFX", "Tracking"},
	"Real Estate":      {"3D/Camera", "Tracking", "Easing/Keyframe"},
	"Talking Head":     {"Text/Typography", "Easing/Keyframe"},
}

var nicheTags = map[string][]string{
	"UI Motion":        {"ui", "app", "saas", "interface", "screen", "tech"},
	"VFX / Blender 3D": {"vfx", "3d", "blender", "cinematic", "particles"},
	"Real Estate":      {"real estate", "realestate", "property", "house", "interior", "architecture"},
	"Talking Head":     {"talking", "subtitle", "caption", "podcast", "interview", "lower third"},
}

// templateExts follows the direction's software (QT-05 step 5).
func templateExts(software string) []string {
	sw := strings.ToLower(software)
	var out []string
	add := func(e ...string) {
		for _, x := range e {
			if !contains(out, x) {
				out = append(out, x)
			}
		}
	}
	if strings.Contains(sw, "after effects") || strings.Contains(sw, "ae") {
		add(".aep", ".mogrt")
	}
	if strings.Contains(sw, "premiere") {
		add(".prproj", ".mogrt")
	}
	if strings.Contains(sw, "blender") {
		add(".blend")
	}
	if len(out) == 0 {
		add(".aep", ".mogrt")
	}
	return out
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// NewBrief turns the chosen direction into what the agent searches for.
func NewBrief(niche string, c Chosen) Brief {
	if c.Flow == "" {
		c.Flow = "speed_edit"
	}
	if c.Mood == "" {
		c.Mood = direction.NicheMood[niche]
	}
	if c.BPM == 0 {
		c.BPM = map[string]int{"speed_edit": 120, "master_craft": 95}[c.Flow]
	}
	sfx := []string{"whoosh", "impact", "riser"}
	if niche == "UI Motion" || niche == "Talking Head" {
		sfx = append(sfx, "click")
	}
	if c.Flow == "master_craft" {
		sfx = append(sfx, "ambience")
	}
	groups := append([]string(nil), nicheScriptGroups[niche]...)
	if c.Flow == "master_craft" && !contains(groups, "Glow/VFX") {
		groups = append(groups, "Glow/VFX")
	}
	return Brief{Niche: niche, Flow: c.Flow, Software: c.Software,
		Music:     MusicBrief{BPM: c.BPM, Mood: c.Mood, Tolerance: 5, Count: 3, PreviewSec: 30},
		SFX:       SFXBrief{Categories: sfx, PerCategory: 2},
		Templates: TemplateBrief{Exts: templateExts(c.Software), Tags: nicheTags[niche], Count: 3},
		AEScripts: ScriptBrief{Groups: groups},
		Thumbnail: true, Figma: []FigmaExport{}, Exclude: []string{}}
}

// ChosenDirection reads the option the CEO selected at Gate 3. Reports without data (simulated Skill 03 in dev, or
// projects from before wave 12) fall back to the niche defaults; ok tells which.
func ChosenDirection(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) (Chosen, bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT r.payload->'data'->'directions'->d.option_index FROM gate_reports r JOIN gate_decisions d ON d.report_id = r.id
		WHERE r.project_id = $1 AND r.gate = 3 AND d.action = 'select_option' ORDER BY r.attempt DESC LIMIT 1`, projectID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (len(raw) == 0 || string(raw) == "null")) {
		return Chosen{}, false, nil
	}
	if err != nil {
		return Chosen{}, false, err
	}
	var c Chosen
	if json.Unmarshal(raw, &c) != nil || c.Flow == "" {
		return Chosen{}, false, nil
	}
	return c, true, nil
}
