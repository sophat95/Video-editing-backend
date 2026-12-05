package pricing

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// Knowledge base the CEO types in by hand (architecture §9): rate cards and portfolio links per niche.

var (
	ErrCardNotFound  = httpx.New(http.StatusNotFound, "RATE_CARD_NOT_FOUND", "Không tìm thấy gói giá.")
	ErrLinkNotFound  = httpx.New(http.StatusNotFound, "PORTFOLIO_LINK_NOT_FOUND", "Không tìm thấy link portfolio.")
	ErrNicheTaken    = httpx.New(http.StatusConflict, "NICHE_TAKEN", "Ngách này đã có gói giá khác. Mỗi ngách chỉ một gói.")
	ErrNameTaken     = httpx.New(http.StatusConflict, "NAME_TAKEN", "Tên gói đã có.")
	ErrLinkDuplicate = httpx.New(http.StatusConflict, "LINK_DUPLICATE", "Link này đã có trong ngách.")
)

func invalid(fields []string) *httpx.Error {
	return httpx.New(http.StatusBadRequest, "INVALID_RATE_CARD", "Bảng giá thiếu hoặc sai: "+strings.Join(fields, ", ")+".")
}

var niches = map[string]bool{"UI Motion": true, "VFX / Blender 3D": true, "Real Estate": true, "Talking Head": true}

type Service struct{ DB *pgxpool.Pool }

func (s *Service) Cards(ctx context.Context) ([]RateCard, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+cardCols+` FROM rate_cards ORDER BY niche NULLS LAST, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RateCard{}
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func checkCard(c *RateCard) error {
	c.Name, c.StandardDesc, c.ProDesc = strings.TrimSpace(c.Name), strings.TrimSpace(c.StandardDesc), strings.TrimSpace(c.ProDesc)
	bad := c.Validate()
	if c.Niche != nil && *c.Niche == "" {
		c.Niche = nil
	}
	if c.Niche != nil && !niches[*c.Niche] {
		bad = append(bad, "ngách")
	}
	if len(c.Name) > 120 || len(c.StandardDesc) > 500 || len(c.ProDesc) > 500 || c.PriceHigh > 99_999_999 || c.RushRate > 5 ||
		c.RevisionFee < 0 || c.RevisionFee > 1_000_000 || c.FreeRevisions < 0 || c.FreeRevisions > 20 || c.StandardDays > 90 || c.ProDays > 90 ||
		strings.ContainsRune(c.Name+c.StandardDesc+c.ProDesc, 0) {
		bad = append(bad, "giá trị vượt giới hạn")
	}
	if len(bad) > 0 {
		return invalid(bad)
	}
	return nil
}

func mapUnique(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		if strings.Contains(pe.ConstraintName, "niche") {
			return ErrNicheTaken
		}
		return ErrNameTaken
	}
	return err
}

func (s *Service) SaveCard(ctx context.Context, id *uuid.UUID, c RateCard) (*RateCard, error) {
	if err := checkCard(&c); err != nil {
		return nil, err
	}
	args := []any{c.Name, c.Niche, c.Unit, c.PriceLow, c.PriceHigh, c.StandardDesc, c.ProDesc, c.StandardDays, c.ProDays, c.RushRate, c.RevisionFee, c.FreeRevisions}
	var row pgx.Row
	if id == nil {
		row = s.DB.QueryRow(ctx, `INSERT INTO rate_cards (name, niche, unit, price_low, price_high, standard_desc, pro_desc, standard_days, pro_days, rush_rate,
			revision_fee, free_revisions) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING `+cardCols, args...)
	} else {
		row = s.DB.QueryRow(ctx, `UPDATE rate_cards SET name=$1, niche=$2, unit=$3, price_low=$4, price_high=$5, standard_desc=$6, pro_desc=$7,
			standard_days=$8, pro_days=$9, rush_rate=$10, revision_fee=$11, free_revisions=$12, updated_at=NOW() WHERE id=$13 RETURNING `+cardCols, append(args, *id)...)
	}
	out, err := scanCard(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCardNotFound
	}
	if err != nil {
		return nil, mapUnique(err)
	}
	return out, nil
}

type Link struct {
	ID       uuid.UUID `json:"id"`
	Niche    string    `json:"niche"`
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	IsPublic bool      `json:"is_public"`
}

func (s *Service) Links(ctx context.Context) ([]Link, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, niche, title, url, is_public FROM portfolio_links ORDER BY niche, created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Link])
}

func (s *Service) AddLink(ctx context.Context, l Link) (*Link, error) {
	l.Title, l.URL = strings.TrimSpace(l.Title), strings.TrimSpace(l.URL)
	u, err := url.Parse(l.URL)
	if !niches[l.Niche] || l.Title == "" || len(l.Title) > 200 || len(l.URL) > 500 || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		strings.ContainsRune(l.Title, 0) {
		return nil, httpx.New(http.StatusBadRequest, "INVALID_PORTFOLIO_LINK", "Cần ngách (1 trong 4), tiêu đề và link http(s).")
	}
	err = s.DB.QueryRow(ctx, `INSERT INTO portfolio_links (niche, title, url) VALUES ($1,$2,$3) RETURNING id`, l.Niche, l.Title, l.URL).Scan(&l.ID)
	l.IsPublic = false
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return nil, ErrLinkDuplicate
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// SetPublic shows or hides a portfolio item on the landing (M12.2). The CEO ticks it only when the client of that
// project agreed (QT-07 Q-01); new links start private.
func (s *Service) SetPublic(ctx context.Context, id uuid.UUID, public bool) (*Link, error) {
	l := &Link{}
	err := s.DB.QueryRow(ctx, `UPDATE portfolio_links SET is_public = $2 WHERE id = $1 RETURNING id, niche, title, url, is_public`, id, public).
		Scan(&l.ID, &l.Niche, &l.Title, &l.URL, &l.IsPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLinkNotFound
	}
	return l, err
}

// PublicLink is what the landing shows (D7-06): only items marked public.
type PublicLink struct {
	Niche string `json:"niche"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

func (s *Service) PublicLinks(ctx context.Context) ([]PublicLink, error) {
	rows, err := s.DB.Query(ctx, `SELECT niche, title, url FROM portfolio_links WHERE is_public ORDER BY created_at DESC LIMIT 60`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PublicLink])
}

func (s *Service) DeleteLink(ctx context.Context, id uuid.UUID) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM portfolio_links WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrLinkNotFound
	}
	return err
}

type Handler struct{ Svc *Service }

func (h Handler) Routes(g *gin.RouterGroup) {
	g.GET("/rate-cards", h.listCards)
	g.POST("/rate-cards", h.saveCard)
	g.PUT("/rate-cards/:id", h.saveCard)
	g.GET("/portfolio-links", h.listLinks)
	g.POST("/portfolio-links", h.addLink)
	g.DELETE("/portfolio-links/:id", h.deleteLink)
	g.PUT("/portfolio-links/:id/public", h.setPublic)
}

// PublicRoutes need no login.
func (h Handler) PublicRoutes(g *gin.RouterGroup) { g.GET("/public/portfolio", h.publicLinks) }

func (h Handler) setPublic(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrLinkNotFound)
		return
	}
	var in struct {
		IsPublic *bool `json:"is_public"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.IsPublic == nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	l, err := h.Svc.SetPublic(c.Request.Context(), id, *in.IsPublic)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, l)
}

func (h Handler) publicLinks(c *gin.Context) {
	items, err := h.Svc.PublicLinks(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) listCards(c *gin.Context) {
	items, err := h.Svc.Cards(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) saveCard(c *gin.Context) {
	var in RateCard
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid([]string{"định dạng"}))
		return
	}
	var id *uuid.UUID
	status := http.StatusCreated
	if raw := c.Param("id"); raw != "" {
		v, err := uuid.Parse(raw)
		if err != nil {
			httpx.Abort(c, ErrCardNotFound)
			return
		}
		id, status = &v, http.StatusOK
	}
	out, err := h.Svc.SaveCard(c.Request.Context(), id, in)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(status, out)
}

func (h Handler) listLinks(c *gin.Context) {
	items, err := h.Svc.Links(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) addLink(c *gin.Context) {
	var in Link
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	out, err := h.Svc.AddLink(c.Request.Context(), in)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusCreated, out)
}

func (h Handler) deleteLink(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrLinkNotFound)
		return
	}
	if err := h.Svc.DeleteLink(c.Request.Context(), id); err != nil {
		httpx.Abort(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
