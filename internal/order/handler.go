package order

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/customer"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

type Handler struct {
	Svc           *Service
	WebhookSecret string
	Reconciler    *Reconciler // nil when SEPAY_API_KEY is not set
}

var ErrNoReconcile = httpx.New(http.StatusConflict, "RECONCILE_UNAVAILABLE", "Chưa cấu hình SEPAY_API_KEY nên chưa đối soát được.")

// ShopRoutes need the buyer cookie.
func (h Handler) ShopRoutes(g *gin.RouterGroup, requireCustomer gin.HandlerFunc) {
	s := g.Group("/shop", requireCustomer)
	s.POST("/orders", h.create)
	s.GET("/orders/:code", h.get)
	s.GET("/me/products", h.owned)
	s.POST("/me/products/:slug/download", h.download)
}

// AdminRoutes: reads need the CEO MFA session; anything about money also needs a fresh check (architecture §8).
func (h Handler) AdminRoutes(g *gin.RouterGroup, fresh gin.HandlerFunc) {
	g.GET("/admin/orders", h.list)
	g.GET("/admin/orders/:id/events", h.events)
	g.POST("/admin/orders/:id/confirm", fresh, h.confirm)
	g.POST("/admin/orders/:id/refunded", fresh, h.refunded)
	g.GET("/admin/students", h.students)
	g.POST("/admin/students/:code/joined", h.joined)
	g.GET("/admin/bank-transactions", h.txns)
	g.POST("/admin/bank-transactions/:id/resolve", fresh, h.resolve)
	g.POST("/admin/payments/reconcile", h.reconcile)
}

// WebhookRoutes is public: the signature is the only credential.
func (h Handler) WebhookRoutes(g *gin.RouterGroup) { g.POST("/webhooks/sepay", h.webhook) }

func reply(c *gin.Context, status int, v any, err error) {
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(status, v)
}

func (h Handler) create(c *gin.Context) {
	var in struct {
		ProductSlug string `json:"product_slug"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.ProductSlug == "" {
		httpx.Abort(c, ErrBadInput)
		return
	}
	o, err := h.Svc.Create(c.Request.Context(), customer.Current(c).ID, in.ProductSlug)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	o.CustomerEmail = ""
	c.JSON(http.StatusCreated, gin.H{"order": o, "payment": h.Svc.Payment(o)})
}

func (h Handler) get(c *gin.Context) {
	o, err := h.Svc.ForCustomer(c.Request.Context(), customer.Current(c).ID, c.Param("code"))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"order": o, "payment": h.Svc.Payment(o)})
}

func (h Handler) owned(c *gin.Context) {
	items, err := h.Svc.Owned(c.Request.Context(), customer.Current(c).ID)
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) download(c *gin.Context) {
	d, err := h.Svc.Download(c.Request.Context(), customer.Current(c).ID, c.Param("slug"), c.ClientIP())
	reply(c, http.StatusOK, d, err)
}

func (h Handler) students(c *gin.Context) {
	items, err := h.Svc.Students(c.Request.Context(), c.Query("q"), c.Query("status"))
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) joined(c *gin.Context) {
	st, err := h.Svc.MarkJoined(c.Request.Context(), c.Param("code"), ceo(c))
	reply(c, http.StatusOK, st, err)
}

func (h Handler) list(c *gin.Context) {
	items, err := h.Svc.List(c.Request.Context(), c.Query("status"))
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) txns(c *gin.Context) {
	items, err := h.Svc.Transactions(c.Request.Context(), c.Query("status"))
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

type noteIn struct {
	Note      string `json:"note"`
	OrderCode string `json:"order_code"`
}

func (h Handler) orderAction(c *gin.Context, fn func(id uuid.UUID, note string) (*Order, error)) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrNotFound)
		return
	}
	var in noteIn
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	o, err := fn(id, in.Note)
	reply(c, http.StatusOK, o, err)
}

func ceo(c *gin.Context) Actor {
	a := Actor{IP: c.ClientIP()}
	if id, ok := auth.CurrentUserID(c); ok {
		a.UserID = &id
	}
	return a
}

func (h Handler) confirm(c *gin.Context) {
	h.orderAction(c, func(id uuid.UUID, n string) (*Order, error) { return h.Svc.Confirm(c.Request.Context(), id, ceo(c), n) })
}

func (h Handler) refunded(c *gin.Context) {
	h.orderAction(c, func(id uuid.UUID, n string) (*Order, error) {
		return h.Svc.MarkRefunded(c.Request.Context(), id, ceo(c), n)
	})
}

func (h Handler) events(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Abort(c, ErrNotFound)
		return
	}
	items, err := h.Svc.Events(c.Request.Context(), id)
	reply(c, http.StatusOK, gin.H{"items": items}, err)
}

func (h Handler) resolve(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		httpx.Abort(c, ErrTxnNotFound)
		return
	}
	var in noteIn
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	t, err := h.Svc.ResolveTxn(c.Request.Context(), id, ceo(c), in.OrderCode, in.Note)
	reply(c, http.StatusOK, t, err)
}

func (h Handler) reconcile(c *gin.Context) {
	if h.Reconciler == nil {
		httpx.Abort(c, ErrNoReconcile)
		return
	}
	n, err := h.Reconciler.Run(c.Request.Context())
	reply(c, http.StatusOK, gin.H{"outcomes": n}, err)
}

// webhook: verify, log every call (E11), process once. Business outcomes answer 200 {"success": true} so SePay
// does not retry forever; only a database failure answers 500 so the notification comes again.
func (h Handler) webhook(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 64<<10))
	if err != nil {
		httpx.Abort(c, ErrBadInput)
		return
	}
	ctx := c.Request.Context()
	if !VerifySignature(h.WebhookSecret, c.GetHeader("X-Sepay-Signature"), c.GetHeader("X-Sepay-Timestamp"), body, time.Now()) {
		h.Svc.LogWebhook(ctx, c.ClientIP(), false, "bad_signature", nil, body)
		httpx.Abort(c, ErrSignature)
		return
	}
	t, err := ParseWebhook(body)
	if err != nil {
		h.Svc.LogWebhook(ctx, c.ClientIP(), true, "bad_body", nil, body)
		c.JSON(http.StatusOK, gin.H{"success": true})
		return
	}
	out, err := h.Svc.Process(ctx, t, "webhook")
	if err != nil {
		h.Svc.LogWebhook(ctx, c.ClientIP(), true, "error", &t.SepayID, body)
		_ = c.Error(errors.Join(errors.New("sepay webhook"), err))
		httpx.Abort(c, httpx.ErrInternal)
		return
	}
	h.Svc.LogWebhook(ctx, c.ClientIP(), true, out, &t.SepayID, body)
	c.JSON(http.StatusOK, gin.H{"success": true, "outcome": out})
}
