package lead

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
	"github.com/sophat95/Video-editing-backend/internal/project"
)

type Handler struct{ Svc *Service }

func (h Handler) scanID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrScanNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func (h Handler) PasteUpwork(c *gin.Context) {
	var in UpworkInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadUpwork)
		return
	}
	l, err := h.Svc.PasteUpwork(c.Request.Context(), in)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusCreated, l)
}

func (h Handler) Inbox(c *gin.Context) {
	items, err := h.Svc.Inbox(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) QueueScan(c *gin.Context) {
	sc, err := h.Svc.QueueScan(c.Request.Context(), "manual")
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusAccepted, sc)
}

func (h Handler) List(c *gin.Context) {
	items, err := h.Svc.List(c.Request.Context())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) Get(c *gin.Context) {
	id, ok := h.scanID(c)
	if !ok {
		return
	}
	sc, err := h.Svc.Get(c.Request.Context(), id)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, sc)
}

func (h Handler) Decide(c *gin.Context) {
	id, ok := h.scanID(c)
	if !ok {
		return
	}
	var in DecisionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrInvalidAction)
		return
	}
	uid, _ := uuid.Parse(auth.Current(c).Subject)
	sc, err := h.Svc.Decide(c.Request.Context(), id, in, project.Actor{UserID: uid, IP: c.ClientIP()})
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, sc)
}

// Routes: reads and paste need an MFA session; the Gate 1 decision also needs a fresh check (architecture §8).
func (h Handler) Routes(g *gin.RouterGroup, fresh gin.HandlerFunc) {
	g.POST("/leads/upwork", h.PasteUpwork)
	g.GET("/leads/inbox", h.Inbox)
	g.POST("/scans", h.QueueScan)
	g.GET("/scans", h.List)
	g.GET("/scans/:id", h.Get)
	g.POST("/scans/:id/decision", fresh, h.Decide)
}
