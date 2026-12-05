package studio

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// Tick handles every waiting report whose agent job ended, then opens S5 if the last one is 7+ days old.
func (s *Service) Tick(ctx context.Context, log *slog.Logger) error {
	rows, err := s.DB.Query(ctx, `SELECT r.id, r.gate, r.item_id, r.note, j.status, j.error, j.result FROM studio_reports r JOIN agent_jobs j ON j.id = r.agent_job_id
		WHERE r.status = 'waiting' AND j.status IN ('done', 'failed', 'blocked') ORDER BY r.created_at LIMIT 20`)
	if err != nil {
		return err
	}
	type w struct {
		id     uuid.UUID
		gate   int
		item   *uuid.UUID
		note   *string
		status string
		errTxt *string
		result []byte
	}
	var todo []w
	for rows.Next() {
		var x w
		if err := rows.Scan(&x.id, &x.gate, &x.item, &x.note, &x.status, &x.errTxt, &x.result); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, x)
	}
	rows.Close()
	for _, x := range todo {
		note := ""
		if x.note != nil {
			note = *x.note
		}
		if x.status != "done" {
			msg := "Máy dựng không làm được bước này"
			if x.errTxt != nil {
				msg = *x.errTxt
			}
			if _, err := s.DB.Exec(ctx, `UPDATE studio_reports SET status = 'failed', error = $2 WHERE id = $1 AND status = 'waiting'`, x.id, msg); err != nil {
				return err
			}
			continue
		}
		var payload []byte
		switch x.gate {
		case 1:
			var res struct {
				Candidates []Candidate `json:"candidates"`
			}
			_ = json.Unmarshal(x.result, &res)
			var lessons int
			if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM style_playbooks`).Scan(&lessons); err != nil {
				return err
			}
			rep, _ := S1Report(res.Candidates, lessons, note, false)
			payload = present(rep)
		case 2:
			var res PackageResult
			_ = json.Unmarshal(x.result, &res)
			rows, err := s.DB.Query(ctx, `SELECT `+itemCols+` FROM studio_items WHERE id = $1`, x.item)
			if err != nil {
				return err
			}
			var it Item
			if rows.Next() {
				if err := rows.Scan(&it.ID, &it.Slug, &it.Name, &it.Type, &it.Status, &it.PriceVND, &it.Semver, &it.Source, &it.Card, &it.ProductID, &it.CreatedAt, &it.UpdatedAt); err != nil {
					rows.Close()
					return err
				}
			}
			rows.Close()
			payload = present(S2Report(it, res, note))
			if _, err := s.DB.Exec(ctx, `UPDATE studio_items SET status = 's2', updated_at = NOW() WHERE id = $1`, x.item); err != nil {
				return err
			}
		}
		if _, err := s.DB.Exec(ctx, `UPDATE studio_reports SET status = 'presented', payload = $2 WHERE id = $1 AND status = 'waiting'`, x.id, payload); err != nil {
			return err
		}
		if log != nil {
			log.Info("studio report presented", "report_id", x.id, "gate", x.gate)
		}
	}
	var last *time.Time
	if err := s.DB.QueryRow(ctx, `SELECT max(created_at) FROM studio_reports WHERE gate = 5`).Scan(&last); err != nil {
		return err
	}
	if last == nil || time.Since(*last) >= 7*24*time.Hour {
		if _, err := s.WeeklyNow(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Handler: CEO routes (MFA session; decisions and actions need a fresh check like project Gates).
type Handler struct{ Svc *Service }

func (h Handler) Routes(g *gin.RouterGroup, fresh gin.HandlerFunc, actor func(*gin.Context) Actor) {
	g.GET("/studio", h.overview)
	g.GET("/studio/reports/:id", h.report)
	g.POST("/studio/scans", fresh, h.scan)
	g.POST("/studio/weekly", fresh, h.weekly)
	g.POST("/studio/items/:id/launch", fresh, h.launch)
	g.POST("/studio/reports/:id/retry", fresh, h.retry)
	g.POST("/studio/reports/:id/decision", fresh, func(c *gin.Context) {
		id, ok := uid(c)
		if !ok {
			return
		}
		var in DecisionInput
		if err := c.ShouldBindJSON(&in); err != nil {
			httpx.Abort(c, httpx.ErrBadRequest)
			return
		}
		r, err := h.Svc.Decide(c.Request.Context(), id, in, actor(c))
		reply(c, r, err)
	})
}

func uid(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrNotFound)
		return id, false
	}
	return id, true
}

func reply(c *gin.Context, v any, err error) {
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
}

func (h Handler) overview(c *gin.Context) {
	items, reps, err := h.Svc.Overview(c.Request.Context())
	reply(c, gin.H{"items": items, "reports": reps}, err)
}

func (h Handler) report(c *gin.Context) {
	if id, ok := uid(c); ok {
		r, err := h.Svc.Report(c.Request.Context(), id)
		reply(c, r, err)
	}
}

func (h Handler) scan(c *gin.Context) {
	var in struct {
		Note string `json:"note"`
	}
	_ = c.ShouldBindJSON(&in)
	r, err := h.Svc.Scan(c.Request.Context(), in.Note)
	reply(c, r, err)
}

func (h Handler) weekly(c *gin.Context) {
	r, err := h.Svc.WeeklyNow(c.Request.Context())
	reply(c, r, err)
}

func (h Handler) launch(c *gin.Context) {
	if id, ok := uid(c); ok {
		r, err := h.Svc.Launch(c.Request.Context(), id)
		reply(c, r, err)
	}
}

func (h Handler) retry(c *gin.Context) {
	if id, ok := uid(c); ok {
		r, err := h.Svc.Retry(c.Request.Context(), id)
		reply(c, r, err)
	}
}
