package customer

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/sophat95/Video-editing-backend/internal/auth"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// The session cookie is HttpOnly, SameSite=Lax, Path=/; __Host- (Secure) in production. The website proxies /api
// on its own origin, so the cookie stays first-party.
func CookieName(production bool) string {
	if production {
		return "__Host-cao_shop"
	}
	return "cao_shop"
}

type Handler struct {
	Svc        *Service
	Production bool
}

func (h Handler) Routes(g *gin.RouterGroup, limit gin.HandlerFunc) {
	s := g.Group("/shop")
	s.POST("/auth/otp/request", limit, h.request)
	s.POST("/auth/otp/verify", limit, h.verify)
	s.POST("/auth/logout", h.RequireCustomer(), h.logout)
	s.GET("/me", h.RequireCustomer(), h.me)
}

const customerKey, claimsKey = "customer", "shop_claims"

// RequireCustomer reads the shop cookie. Admin bearer tokens are not accepted here.
func (h Handler) RequireCustomer() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(CookieName(h.Production))
		if err != nil || raw == "" {
			httpx.Abort(c, ErrUnauth)
			return
		}
		cu, cl, err := h.Svc.Authenticate(c.Request.Context(), raw)
		if err != nil {
			h.clear(c)
			httpx.Abort(c, err)
			return
		}
		c.Set(customerKey, cu)
		c.Set(claimsKey, cl)
		c.Next()
	}
}

func Current(c *gin.Context) *Customer { v, _ := c.Get(customerKey); cu, _ := v.(*Customer); return cu }

func (h Handler) setCookie(c *gin.Context, tok string, exp time.Time) {
	http.SetCookie(c.Writer, &http.Cookie{Name: CookieName(h.Production), Value: tok, Path: "/", Expires: exp, MaxAge: int(time.Until(exp).Seconds()),
		HttpOnly: true, Secure: h.Production, SameSite: http.SameSiteLaxMode})
}

func (h Handler) clear(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{Name: CookieName(h.Production), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: h.Production, SameSite: http.SameSiteLaxMode})
}

func (h Handler) request(c *gin.Context) {
	var in struct {
		Email string `json:"email"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrEmail)
		return
	}
	if err := h.Svc.RequestOTP(c.Request.Context(), in.Email, c.ClientIP()); err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"sent": true, "expires_in_seconds": int(OTPTTL.Seconds()),
		"message": "Nếu email hợp lệ, mã 6 số đã được gửi. Mã có hiệu lực 10 phút."})
}

func (h Handler) verify(c *gin.Context) {
	var in struct {
		Email string `json:"email"`
		Code  string `json:"code"`
		Name  string `json:"name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, ErrCode)
		return
	}
	cu, tok, exp, err := h.Svc.VerifyOTP(c.Request.Context(), in.Email, in.Code, in.Name)
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	h.setCookie(c, tok, exp)
	c.JSON(http.StatusOK, gin.H{"customer": cu})
}

func (h Handler) me(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"customer": Current(c)}) }

func (h Handler) logout(c *gin.Context) {
	v, _ := c.Get(claimsKey)
	if cl, ok := v.(*auth.ShopClaims); ok {
		if err := h.Svc.Logout(c.Request.Context(), cl); err != nil {
			httpx.Abort(c, err)
			return
		}
	}
	h.clear(c)
	c.Status(http.StatusNoContent)
}
