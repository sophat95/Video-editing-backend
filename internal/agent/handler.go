package agent

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

type Handler struct{ Svc *Service }

const deviceKey = "agent_device"

// AgentRoutes are for the Electron agent: register with a pairing code, then a device token for everything else.
func (h Handler) AgentRoutes(g *gin.RouterGroup, registerLimit gin.HandlerFunc) {
	a := g.Group("/agent")
	a.POST("/register", registerLimit, h.register)
	d := a.Group("", h.RequireDevice())
	d.GET("/me", h.me)
	d.GET("/jobs/next", h.next)
	d.POST("/jobs/:id/result", h.result)
	d.POST("/jobs/:id/heartbeat", h.heartbeat)
	d.POST("/jobs/:id/uploads", h.startUpload)
	d.POST("/jobs/:id/uploads/:uid/complete", h.completeUpload)
	d.GET("/jobs/:id/files", h.download)
}

// AdminRoutes need the CEO MFA session; revoking also needs a fresh check.
func (h Handler) AdminRoutes(g *gin.RouterGroup, fresh gin.HandlerFunc) {
	g.GET("/admin/agent/devices", h.devices)
	g.POST("/admin/agent/pairings", fresh, h.pairing)
	g.POST("/admin/agent/devices/:id/revoke", fresh, h.revoke)
	g.GET("/admin/agent/jobs", h.jobs)
	g.GET("/admin/agent/jobs/:id", h.job)
	g.POST("/admin/agent/jobs", h.createJob)
	g.GET("/admin/agent/audit", h.audit)
}

// RequireDevice accepts only "Authorization: Bearer agt_…". CEO and buyer tokens are refused here.
func (h Handler) RequireDevice() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok {
			httpx.Abort(c, ErrDeviceAuth)
			return
		}
		d, err := h.Svc.Authenticate(c.Request.Context(), raw, c.ClientIP())
		if err != nil {
			httpx.Abort(c, err)
			return
		}
		c.Set(deviceKey, d)
		c.Next()
	}
}

func device(c *gin.Context) *Device { return c.MustGet(deviceKey).(*Device) }

func reply(c *gin.Context, status int, v any, err error) {
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(status, v)
}

func uid(c *gin.Context, name string, nf error) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		httpx.Abort(c, nf)
		return uuid.Nil, false
	}
	return id, true
}

func (h Handler) register(c *gin.Context) {
	var in RegisterInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	d, tok, err := h.Svc.Register(c.Request.Context(), in, c.ClientIP())
	reply(c, http.StatusCreated, gin.H{"device": d, "token": tok}, err)
}

func (h Handler) me(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"device": device(c)}) }

// next: 200 {job} or 204 when nothing arrived within ?wait= seconds (max 30).
func (h Handler) next(c *gin.Context) {
	w, _ := strconv.Atoi(c.DefaultQuery("wait", "25"))
	j, err := h.Svc.Next(c.Request.Context(), device(c), time.Duration(w)*time.Second)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	if j == nil {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, gin.H{"job": j})
}

func (h Handler) result(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	var in ResultInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	j, err := h.Svc.Finish(c.Request.Context(), device(c), id, in)
	reply(c, http.StatusOK, gin.H{"job": j}, err)
}

func (h Handler) heartbeat(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	if err := h.Svc.Heartbeat(c.Request.Context(), device(c), id); err != nil {
		httpx.Abort(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h Handler) startUpload(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	var in UploadInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	t, err := h.Svc.StartUpload(c.Request.Context(), device(c), id, in)
	reply(c, http.StatusCreated, t, err)
}

// download streams a file of the job's own project from the artifacts bucket (Skill 05 reads the Skill 03 .srt).
func (h Handler) download(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	body, size, err := h.Svc.Download(c.Request.Context(), device(c), id, c.Query("key"))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	defer body.Close()
	c.DataFromReader(http.StatusOK, size, "application/octet-stream", body, nil)
}

func (h Handler) completeUpload(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	upID, ok := uid(c, "uid", ErrUploadState)
	if !ok {
		return
	}
	var in CompleteInput
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	u, err := h.Svc.CompleteUpload(c.Request.Context(), device(c), id, upID, in)
	reply(c, http.StatusOK, u, err)
}

func ceoID(c *gin.Context) uuid.UUID { id, _ := auth.CurrentUserID(c); return id }

func (h Handler) devices(c *gin.Context) {
	items, err := h.Svc.Devices(c.Request.Context())
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) pairing(c *gin.Context) {
	code, exp, err := h.Svc.CreatePairing(c.Request.Context(), ceoID(c))
	reply(c, http.StatusCreated, gin.H{"code": code, "expires_at": exp}, err)
}

func (h Handler) revoke(c *gin.Context) {
	id, ok := uid(c, "id", ErrDevice)
	if !ok {
		return
	}
	d, err := h.Svc.Revoke(c.Request.Context(), id, ceoID(c))
	reply(c, http.StatusOK, d, err)
}

func (h Handler) jobs(c *gin.Context) {
	items, err := h.Svc.Jobs(c.Request.Context())
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) job(c *gin.Context) {
	id, ok := uid(c, "id", ErrJobNotFound)
	if !ok {
		return
	}
	j, err := h.Svc.Job(c.Request.Context(), id)
	reply(c, http.StatusOK, j, err)
}

func (h Handler) createJob(c *gin.Context) {
	var in NewJob
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	j, err := h.Svc.CreateJob(c.Request.Context(), in, ceoID(c))
	reply(c, http.StatusCreated, j, err)
}

func (h Handler) audit(c *gin.Context) {
	items, err := h.Svc.Audit(c.Request.Context())
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}
