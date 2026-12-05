package auth

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// CookiePath must be a prefix of every route that reads the refresh cookie (auth-flow §7-B #5).
const CookiePath = "/api/v1/auth"

type Handler struct {
	Svc        *Service
	Production bool
}

// cookieName: "__Secure-" prefix requires HTTPS, so plain-HTTP dev uses a bare name (auth-flow §1.1).
func (h Handler) cookieName() string {
	if h.Production {
		return "__Secure-rt"
	}
	return "rt"
}

func (h Handler) setRefresh(c *gin.Context, raw string, exp time.Time) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(h.cookieName(), raw, int(time.Until(exp).Seconds()), CookiePath, "", h.Production, true)
}

func (h Handler) clearRefresh(c *gin.Context) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(h.cookieName(), "", -1, CookiePath, "", h.Production, true)
}

// native clients (mobile, Electron) have no cookie jar and send/receive the refresh token in the body.
func native(c *gin.Context) bool { return c.GetHeader("X-Client-Type") == "native" }

func meta(c *gin.Context) Meta {
	ua := c.Request.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	return Meta{IP: c.ClientIP(), UserAgent: ua}
}

type tokenResponse struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	ExpiresAt    time.Time `json:"expires_at"`
	MFA          bool      `json:"mfa"`
	RefreshToken string    `json:"refresh_token,omitempty"`
}

func (h Handler) writeTokens(c *gin.Context, p *TokenPair, extra gin.H) {
	resp := tokenResponse{AccessToken: p.AccessToken, TokenType: "Bearer", ExpiresAt: p.AccessExpires, MFA: p.MFA}
	if native(c) {
		resp.RefreshToken = p.RefreshToken
	} else {
		h.setRefresh(c, p.RefreshToken, p.RefreshExpires)
	}
	c.Header("Cache-Control", "no-store")
	if extra == nil {
		c.JSON(http.StatusOK, resp)
		return
	}
	extra["access_token"], extra["token_type"], extra["expires_at"], extra["mfa"] = resp.AccessToken, resp.TokenType, resp.ExpiresAt, resp.MFA
	if resp.RefreshToken != "" {
		extra["refresh_token"] = resp.RefreshToken
	}
	c.JSON(http.StatusOK, extra)
}

func (h Handler) refreshFromRequest(c *gin.Context, body string) string {
	if body != "" {
		return body
	}
	v, _ := c.Cookie(h.cookieName())
	return v
}

func (h Handler) Login(c *gin.Context) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	res, err := h.Svc.Login(c.Request.Context(), in.Email, in.Password, meta(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	if res.MFARequired {
		c.JSON(http.StatusOK, gin.H{"mfa_required": true, "mfa_token": res.MFAToken})
		return
	}
	h.writeTokens(c, res.Tokens, gin.H{"mfa_required": false, "mfa_setup_required": true})
}

func (h Handler) VerifyMFA(c *gin.Context) {
	var in struct {
		MFAToken string `json:"mfa_token"`
		Code     string `json:"code"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	p, err := h.Svc.VerifyMFA(c.Request.Context(), in.MFAToken, in.Code, meta(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	h.writeTokens(c, p, nil)
}

func (h Handler) Renew(c *gin.Context) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = c.ShouldBindJSON(&in)
	p, err := h.Svc.Renew(c.Request.Context(), h.refreshFromRequest(c, in.RefreshToken), meta(c))
	if err != nil {
		h.clearRefresh(c)
		httpx.Abort(c, err)
		return
	}
	h.writeTokens(c, p, nil)
}

func (h Handler) Logout(c *gin.Context) {
	var in struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = c.ShouldBindJSON(&in)
	if err := h.Svc.Logout(c.Request.Context(), claims(c), h.refreshFromRequest(c, in.RefreshToken), meta(c)); err != nil {
		httpx.Abort(c, err)
		return
	}
	h.clearRefresh(c)
	c.Status(http.StatusNoContent)
}

func (h Handler) LogoutAll(c *gin.Context) {
	if err := h.Svc.LogoutAll(c.Request.Context(), claims(c), meta(c)); err != nil {
		httpx.Abort(c, err)
		return
	}
	h.clearRefresh(c)
	c.Status(http.StatusNoContent)
}

func (h Handler) Me(c *gin.Context) {
	cl := claims(c)
	uid, _ := uuid.Parse(cl.Subject)
	u, err := h.Svc.Repo.UserByID(c.Request.Context(), uid)
	if err != nil || u == nil {
		httpx.Abort(c, httpx.ErrTokenInvalid)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": u.ID, "email": u.Email, "role": "owner", "mfa_enabled": u.TOTPEnabled,
		"session_mfa": cl.MFA, "auth_time": time.Unix(cl.AuthTime, 0).UTC()})
}

func (h Handler) SetupMFA(c *gin.Context) {
	out, err := h.Svc.SetupMFA(c.Request.Context(), claims(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, out)
}

func (h Handler) EnableMFA(c *gin.Context) {
	var in struct {
		Code         string `json:"code"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Code == "" {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	codes, p, err := h.Svc.EnableMFA(c.Request.Context(), claims(c), in.Code, h.refreshFromRequest(c, in.RefreshToken), meta(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	h.writeTokens(c, p, gin.H{"recovery_codes": codes})
}

func (h Handler) Sessions(c *gin.Context) {
	out, err := h.Svc.Sessions(c.Request.Context(), claims(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

// ---- middleware ----

const claimsKey = "auth_claims"

func claims(c *gin.Context) *Claims { return c.MustGet(claimsKey).(*Claims) }

// CurrentUserID is the CEO behind the request (after RequireAuth), for audit trails in other modules.
func CurrentUserID(c *gin.Context) (uuid.UUID, bool) {
	v, ok := c.Get(claimsKey)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(v.(*Claims).Subject)
	return id, err == nil
}

// Current returns the verified claims of the request (only after RequireAuth).
func Current(c *gin.Context) *Claims { return claims(c) }

// RequireFresh: Gate decisions need a credential check within FreshAge (architecture §8, BR-02).
func (h Handler) RequireFresh() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.Svc.now().Sub(time.Unix(claims(c).AuthTime, 0)) > FreshAge {
			httpx.Abort(c, httpx.ErrReauthRequired)
			return
		}
		c.Next()
	}
}

func (h Handler) Reauth(c *gin.Context) {
	var in struct {
		Code         string `json:"code"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Code == "" {
		httpx.Abort(c, httpx.ErrBadRequest)
		return
	}
	p, err := h.Svc.Reauth(c.Request.Context(), claims(c), in.Code, h.refreshFromRequest(c, in.RefreshToken), meta(c))
	if err != nil {
		httpx.Abort(c, err)
		return
	}
	h.writeTokens(c, p, nil)
}

// RequireAuth accepts any valid admin session, including one that has not enrolled TOTP yet.
// ErrWrongAudience: a shop (buyer) token on a CEO route.
var ErrWrongAudience = httpx.New(http.StatusForbidden, "FORBIDDEN", "Tài khoản khách mua không có quyền ở đây.")

func (h Handler) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok || raw == "" {
			httpx.Abort(c, httpx.ErrTokenInvalid)
			return
		}
		cl, err := h.Svc.Authenticate(c.Request.Context(), raw)
		if err != nil {
			if _, shopErr := h.Svc.Signer.ParseShop(raw); shopErr == nil { // a buyer's token is valid, just not here (D7-02)
				err = ErrWrongAudience
			}
			httpx.Abort(c, err)
			return
		}
		c.Set(claimsKey, cl)
		c.Next()
	}
}

// RequireMFA blocks sessions that have not passed TOTP (architecture §7: TOTP mandatory).
func RequireMFA() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !claims(c).MFA {
			httpx.Abort(c, httpx.ErrMFASetupRequired)
			return
		}
		c.Next()
	}
}

// Routes registers /api/v1/auth/*. There is deliberately no /register route (D2-01).
func (h Handler) Routes(g *gin.RouterGroup, authLimit gin.HandlerFunc) {
	a := g.Group("/auth")
	a.POST("/login", authLimit, h.Login)
	a.POST("/mfa/verify", authLimit, h.VerifyMFA)
	a.POST("/renew", authLimit, h.Renew)
	p := a.Group("", h.RequireAuth())
	p.POST("/logout", h.Logout)
	p.GET("/me", h.Me)
	p.POST("/mfa/setup", h.SetupMFA)
	p.POST("/mfa/enable", h.EnableMFA)
	m := p.Group("", RequireMFA())
	m.POST("/logout-all", h.LogoutAll)
	m.POST("/reauth", authLimit, h.Reauth)
	m.GET("/sessions", h.Sessions)
}
