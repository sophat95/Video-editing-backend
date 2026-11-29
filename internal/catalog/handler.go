package catalog

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

type Handler struct{ Svc *Service }

// AdminRoutes need an MFA session (architecture §8). Public routes show only products on sale.
func (h Handler) AdminRoutes(g *gin.RouterGroup) {
	a := g.Group("/admin/products")
	a.GET("", h.list)
	a.POST("", h.create)
	a.GET("/:id", h.detail)
	a.PUT("/:id", h.update)
	a.POST("/:id/status", h.status)
	a.POST("/:id/versions", h.requestUpload)
	a.POST("/:id/versions/:vid/complete", h.complete)
	a.PUT("/:id/lessons", h.lessons)
}

func (h Handler) PublicRoutes(g *gin.RouterGroup) {
	g.GET("/public/products", h.publicList)
	g.GET("/public/products/:slug", h.publicGet)
}

func (h Handler) id(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func reply(c *gin.Context, status int, v any, err error) {
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(status, v)
}

func (h Handler) list(c *gin.Context) {
	items, err := h.Svc.List(c.Request.Context())
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) create(c *gin.Context) {
	var in ProductInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid("INVALID_PRODUCT", []string{"định dạng"}))
		return
	}
	p, err := h.Svc.Create(c.Request.Context(), in)
	reply(c, http.StatusCreated, p, err)
}

func (h Handler) detail(c *gin.Context) {
	if id, ok := h.id(c); ok {
		d, err := h.Svc.Detail(c.Request.Context(), id)
		reply(c, http.StatusOK, d, err)
	}
}

func (h Handler) update(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in ProductInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid("INVALID_PRODUCT", []string{"định dạng"}))
		return
	}
	p, err := h.Svc.Update(c.Request.Context(), id, in)
	reply(c, http.StatusOK, p, err)
}

func (h Handler) status(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid("INVALID_STATUS", []string{"trạng thái"}))
		return
	}
	p, err := h.Svc.SetStatus(c.Request.Context(), id, in.Status)
	reply(c, http.StatusOK, p, err)
}

func (h Handler) requestUpload(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in UploadInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid("INVALID_VERSION", []string{"định dạng"}))
		return
	}
	t, err := h.Svc.RequestUpload(c.Request.Context(), id, in)
	reply(c, http.StatusCreated, t, err)
}

func (h Handler) complete(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	vid, err := uuid.Parse(c.Param("vid"))
	if err != nil {
		httpx.Abort(c, ErrVersionNotFound)
		return
	}
	v, err := h.Svc.CompleteUpload(c.Request.Context(), id, vid)
	reply(c, http.StatusOK, v, err)
}

func (h Handler) lessons(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in struct {
		Items []Lesson `json:"items"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, invalid("INVALID_LESSONS", []string{"định dạng"}))
		return
	}
	ls, err := h.Svc.SetLessons(c.Request.Context(), id, in.Items)
	reply(c, http.StatusOK, gin.H{"items": ls}, err)
}

// PublicProduct leaves out what only buyers get (group link, files) and internal fields.
type PublicProduct struct {
	Slug              string  `json:"slug"`
	Name              string  `json:"name"`
	Type              string  `json:"type"`
	TypeLabel         string  `json:"type_label"`
	PriceVND          int64   `json:"price_vnd"`
	SupportedSoftware string  `json:"supported_software"`
	Description       string  `json:"description"`
	LatestVersion     *string `json:"latest_version"`
	LessonCount       int     `json:"lesson_count"`
}

func public(p Product) PublicProduct {
	return PublicProduct{Slug: p.Slug, Name: p.Name, Type: p.Type, TypeLabel: p.TypeLabel, PriceVND: p.PriceVND, SupportedSoftware: p.SupportedSoftware,
		Description: p.Description, LatestVersion: p.LatestVersion, LessonCount: p.LessonCount}
}

// PublicLesson has no video link: unlisted videos are for students only (GD-03).
type PublicLesson struct {
	Position        int    `json:"position"`
	Title           string `json:"title"`
	DurationMinutes int    `json:"duration_minutes"`
}

func (h Handler) publicList(c *gin.Context) {
	items, err := h.Svc.Public(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	out := make([]PublicProduct, 0, len(items))
	for _, p := range items {
		out = append(out, public(p))
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

func (h Handler) publicGet(c *gin.Context) {
	p, ls, err := h.Svc.PublicBySlug(c.Request.Context(), c.Param("slug"))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	lessons := make([]PublicLesson, 0, len(ls))
	for _, l := range ls {
		lessons = append(lessons, PublicLesson{Position: l.Position, Title: l.Title, DurationMinutes: l.DurationMinutes})
	}
	c.JSON(http.StatusOK, gin.H{"product": public(*p), "lessons": lessons})
}
