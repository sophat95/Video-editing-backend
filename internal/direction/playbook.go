// Package direction is Skill 03 (QT-04): the editing-PC agent analyses the reference video and footage with FFmpeg,
// the worker transcribes (Whisper) and describes (Vision) on the server, the result is matched against the CEO's
// style playbooks, and Gate 3 presents exactly two directions, each with one flow (BR-01..BR-03).
package direction

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

var (
	ErrPlaybookNotFound = httpx.New(http.StatusNotFound, "PLAYBOOK_NOT_FOUND", "Không tìm thấy bài học.")
	ErrPlaybookTaken    = httpx.New(http.StatusConflict, "PLAYBOOK_TAKEN", "Khóa + bài này đã có.")
)

func invalid(f []string) *httpx.Error {
	return httpx.New(http.StatusBadRequest, "INVALID_PLAYBOOK", "Thiếu hoặc sai: "+strings.Join(f, ", ")+".")
}

var niches = map[string]bool{"UI Motion": true, "VFX / Blender 3D": true, "Real Estate": true, "Talking Head": true}

// Playbook is one aesthetic recipe from a course lesson (QT-04 §10).
type Playbook struct {
	ID         uuid.UUID `json:"id"`
	Course     string    `json:"course"`
	Lesson     string    `json:"lesson"`
	Niche      *string   `json:"niche"`
	BPM        *int      `json:"bpm"`
	CutsPerMin *float64  `json:"cuts_per_min"`
	Flow       string    `json:"flow"` // speed_edit | master_craft
	Fonts      string    `json:"fonts"`
	Software   string    `json:"software"`
	LUT        string    `json:"lut"`
	Notes      string    `json:"notes"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (p *Playbook) check() error {
	p.Course, p.Lesson = strings.TrimSpace(p.Course), strings.TrimSpace(p.Lesson)
	p.Fonts, p.Software, p.LUT, p.Notes = strings.TrimSpace(p.Fonts), strings.TrimSpace(p.Software), strings.TrimSpace(p.LUT), strings.TrimSpace(p.Notes)
	var bad []string
	if p.Course == "" || len([]rune(p.Course)) > 120 || len([]rune(p.Lesson)) > 120 {
		bad = append(bad, "tên khóa / bài")
	}
	if p.Niche != nil && *p.Niche == "" {
		p.Niche = nil
	}
	if p.Niche != nil && !niches[*p.Niche] {
		bad = append(bad, "ngách")
	}
	if p.BPM != nil && (*p.BPM < 40 || *p.BPM > 220) {
		bad = append(bad, "BPM (40-220)")
	}
	if p.CutsPerMin != nil && (*p.CutsPerMin <= 0 || *p.CutsPerMin > 300) {
		bad = append(bad, "số cắt/phút (0-300)")
	}
	if p.Flow == "" {
		p.Flow = "speed_edit"
	}
	if p.Flow != "speed_edit" && p.Flow != "master_craft" {
		bad = append(bad, "luồng")
	}
	if len([]rune(p.Fonts)) > 200 || len([]rune(p.Software)) > 200 || len([]rune(p.LUT)) > 200 || len([]rune(p.Notes)) > 2000 ||
		strings.ContainsRune(p.Course+p.Lesson+p.Fonts+p.Software+p.LUT+p.Notes, 0) {
		bad = append(bad, "nội dung quá dài")
	}
	if len(bad) > 0 {
		return invalid(bad)
	}
	return nil
}

const pbCols = `id, course, lesson, niche, bpm, cuts_per_min::float8, flow, fonts, software, lut, notes, updated_at`

type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func ListPlaybooks(ctx context.Context, q Querier) ([]Playbook, error) {
	rows, err := q.Query(ctx, `SELECT `+pbCols+` FROM style_playbooks ORDER BY course, lesson`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Playbook])
}

type Service struct{ DB *pgxpool.Pool }

func (s *Service) Save(ctx context.Context, id *uuid.UUID, p Playbook) (*Playbook, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	args := []any{p.Course, p.Lesson, p.Niche, p.BPM, p.CutsPerMin, p.Flow, p.Fonts, p.Software, p.LUT, p.Notes}
	var rows pgx.Rows
	var err error
	if id == nil {
		rows, err = s.DB.Query(ctx, `INSERT INTO style_playbooks (course, lesson, niche, bpm, cuts_per_min, flow, fonts, software, lut, notes)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+pbCols, args...)
	} else {
		rows, err = s.DB.Query(ctx, `UPDATE style_playbooks SET course=$1, lesson=$2, niche=$3, bpm=$4, cuts_per_min=$5, flow=$6, fonts=$7, software=$8,
			lut=$9, notes=$10, updated_at=NOW() WHERE id=$11 RETURNING `+pbCols, append(args, *id)...)
	}
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Playbook])
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrPlaybookNotFound
	case errors.As(err, &pe) && pe.Code == "23505":
		return nil, ErrPlaybookTaken
	case err != nil:
		return nil, err
	}
	return &out, nil
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM style_playbooks WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrPlaybookNotFound
	}
	return err
}

type Handler struct{ Svc *Service }

// Routes: the CEO's knowledge base, MFA session (like the rate cards).
func (h Handler) Routes(g *gin.RouterGroup) {
	g.GET("/style-playbooks", h.list)
	g.POST("/style-playbooks", h.save)
	g.PUT("/style-playbooks/:id", h.save)
	g.DELETE("/style-playbooks/:id", h.delete)
}

func (h Handler) list(c *gin.Context) {
	items, err := ListPlaybooks(c.Request.Context(), h.Svc.DB)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) save(c *gin.Context) {
	var in Playbook
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid([]string{"định dạng"}))
		return
	}
	var id *uuid.UUID
	status := http.StatusCreated
	if raw := c.Param("id"); raw != "" {
		v, err := uuid.Parse(raw)
		if err != nil {
			httpx.Abort(c, ErrPlaybookNotFound)
			return
		}
		id, status = &v, http.StatusOK
	}
	p, err := h.Svc.Save(c.Request.Context(), id, in)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(status, p)
}

func (h Handler) delete(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrPlaybookNotFound)
		return
	}
	if err := h.Svc.Delete(c.Request.Context(), id); err != nil {
		httpx.Abort(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
