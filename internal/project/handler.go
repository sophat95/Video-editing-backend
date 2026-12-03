package project

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/gate"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

type Handler struct{ Svc *Service }

func (h Handler) id(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrProjectNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func actor(c *gin.Context) Actor {
	uid, _ := uuid.Parse(auth.Current(c).Subject)
	return Actor{UserID: uid, IP: c.ClientIP()}
}

func (h Handler) List(c *gin.Context) {
	items, err := h.Svc.List(c.Request.Context(), c.DefaultQuery("status", "open"))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) Create(c *gin.Context) {
	var in CreateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	p, err := h.Svc.Create(c.Request.Context(), in, time.Now())
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusCreated, p)
}

// Get returns the project plus the report of its open gate (or the last gate reached).
func (h Handler) Get(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	p, err := h.Svc.Get(c.Request.Context(), id)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	g := p.OpenGate
	if g == 0 {
		g = map[gate.Status]int{gate.Client: 2, gate.Building: 4, gate.Done: 6}[p.Status]
	}
	var rep *Report
	if g > 0 {
		if rep, err = h.Svc.LatestReport(c.Request.Context(), id, g); err != nil {
			httpx.Abort(c, err)
			return
		}
	}
	actions := gate.Allowed[p.OpenGate]
	if actions == nil {
		actions = []gate.Action{}
	}
	c.JSON(http.StatusOK, gin.H{"project": p, "report": rep, "allowed_actions": actions})
}

func (h Handler) Report(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	g, err := strconv.Atoi(c.Param("gate"))
	if err != nil || g < 1 || g > 6 {
		httpx.Abort(c, httpx.ErrNotFound)
		return
	}
	if _, err := h.Svc.Get(c.Request.Context(), id); err != nil {
		httpx.Abort(c, err)
		return
	}
	rep, err := h.Svc.LatestReport(c.Request.Context(), id, g)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	if rep == nil {
		httpx.Abort(c, httpx.New(http.StatusNotFound, "REPORT_NOT_FOUND", "Gate này chưa có báo cáo."))
		return
	}
	c.JSON(http.StatusOK, rep)
}

func (h Handler) Decide(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	g, err := strconv.Atoi(c.Param("gate"))
	if err != nil {
		httpx.Abort(c, ErrGateNotOpen)
		return
	}
	var in DecisionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrInvalidDecision)
		return
	}
	p, err := h.Svc.Decide(c.Request.Context(), id, g, in, actor(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h Handler) ClientResponse(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in ClientResponseInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	p, err := h.Svc.ClientResponse(c.Request.Context(), id, in, actor(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h Handler) Cancel(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) { // the body is optional, a malformed one is not
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	p, err := h.Svc.Cancel(c.Request.Context(), id, in.Reason, actor(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h Handler) Events(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	ev, dec, err := h.Svc.Events(c.Request.Context(), id)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"events": ev, "decisions": dec})
}

func (h Handler) AIUsage(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	rows, total, err := h.Svc.AIUsage(c.Request.Context(), id)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows, "total_cost_usd": total})
}

// Proposal returns the newest proposal (draft, tiers, final text and a download link once chosen).
func (h Handler) Proposal(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	if _, err := h.Svc.Get(c.Request.Context(), id); err != nil {
		httpx.Abort(c, err)
		return
	}
	pr, err := h.Svc.LatestProposal(c.Request.Context(), id)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	if pr == nil {
		httpx.Abort(c, httpx.New(http.StatusNotFound, "PROPOSAL_NOT_FOUND", "Dự án chưa có proposal (Skill 02 chưa chạy)."))
		return
	}
	c.JSON(http.StatusOK, pr)
}

// Retry runs the failed Skill of the open Gate again, optionally with corrected paths (Skill 03 E2/E3).
func (h Handler) Retry(c *gin.Context) {
	id, ok := h.id(c)
	if !ok {
		return
	}
	var in RetryInput
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&in); err != nil {
			httpx.Abort(c, httpx.ErrBadRequest)
			return
		}
	}
	p, err := h.Svc.Retry(c.Request.Context(), id, in, actor(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

// Routes: reads need an MFA session; anything that changes a project also needs a fresh credential check.
func (h Handler) Routes(g *gin.RouterGroup, fresh gin.HandlerFunc) {
	p := g.Group("/projects")
	p.GET("", h.List)
	p.POST("", h.Create)
	p.GET("/:id", h.Get)
	p.GET("/:id/gates/:gate", h.Report)
	p.GET("/:id/events", h.Events)
	p.GET("/:id/ai-usage", h.AIUsage)
	p.GET("/:id/proposal", h.Proposal)
	p.POST("/:id/gates/:gate/decision", fresh, h.Decide)
	p.POST("/:id/client-response", fresh, h.ClientResponse)
	p.POST("/:id/cancel", fresh, h.Cancel)
	p.POST("/:id/retry", fresh, h.Retry)
	g.GET("/reminders", h.Reminders)
	g.POST("/reminders/:id/done", fresh, h.ReminderDone)
}

// Reminders: ?due=today lists what is due now (Cần làm hôm nay); without it, every open reminder.
func (h Handler) Reminders(c *gin.Context) {
	items, err := h.Svc.Reminders(c.Request.Context(), c.Query("due") == "today")
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h Handler) ReminderDone(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrReminderNotFound)
		return
	}
	if err := h.Svc.ReminderDone(c.Request.Context(), id, actor(c)); err != nil {
		httpx.Abort(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
