package middleware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/sophat95/Video-editing-backend/internal/platform/cache"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

// IdempotencyTTL: a retried request inside this window gets the first answer back (D16-04: the network dropped
// after the CEO pressed "Duyệt", the app sends the same request again).
const IdempotencyTTL = 24 * time.Hour

var idemKey = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

var ErrIdemBusy = httpx.New(http.StatusConflict, "IDEMPOTENCY_IN_PROGRESS", "Yêu cầu này đang được xử lý, thử lại sau vài giây.")
var ErrIdemKey = httpx.New(http.StatusBadRequest, "INVALID_IDEMPOTENCY_KEY", "Idempotency-Key phải có 8-100 ký tự chữ, số, - hoặc _.")

type capture struct {
	gin.ResponseWriter
	buf bytes.Buffer
}

func (w *capture) Write(b []byte) (int, error) {
	w.buf.Write(b)
	return w.ResponseWriter.Write(b)
}

type stored struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	Path   string          `json:"path"`
}

// Idempotency is opt-in per request: with an "Idempotency-Key" header on a POST/PUT/DELETE, the first response is
// kept in Redis per user (subject) and key, and a repeat returns it without running the handler again. A repeat
// while the first is still running gets 409; the same key on another path is refused (400). 5xx, 401, 403 and 429
// answers are not kept, so the request can be retried once the cause is fixed.
func Idempotency(rdb *redis.Client, subject func(*gin.Context) string) gin.HandlerFunc {
	return func(c *gin.Context) {
		k := c.GetHeader("Idempotency-Key")
		if k == "" || c.Request.Method == http.MethodGet || rdb == nil {
			c.Next()
			return
		}
		if !idemKey.MatchString(k) {
			httpx.Abort(c, ErrIdemKey)
			return
		}
		key := cache.Prefix + "idem:" + subject(c) + ":" + k
		ctx := c.Request.Context()
		ok, err := rdb.SetNX(ctx, key, `{"status":0}`, IdempotencyTTL).Result()
		if err != nil {
			c.Next() // fail open: the handlers still refuse a second decision on the same report
			return
		}
		if !ok {
			raw, _ := rdb.Get(ctx, key).Bytes()
			var s stored
			_ = json.Unmarshal(raw, &s)
			switch {
			case s.Status == 0:
				httpx.Abort(c, ErrIdemBusy)
			case s.Path != c.Request.URL.Path:
				httpx.Abort(c, ErrIdemKey)
			default:
				c.Header("Idempotent-Replayed", "true")
				c.Data(s.Status, "application/json; charset=utf-8", s.Body)
				c.Abort()
			}
			return
		}
		w := &capture{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		status := w.Status()
		// Not final for this request: server errors, and auth answers (REAUTH_REQUIRED, rate limit) that the client
		// resolves and then retries with the same key.
		if status >= 500 || status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests {
			rdb.Del(ctx, key)
			return
		}
		body := w.buf.Bytes()
		if !json.Valid(body) {
			body = []byte("null")
		}
		b, _ := json.Marshal(stored{Status: status, Body: body, Path: c.Request.URL.Path})
		rdb.Set(ctx, key, b, IdempotencyTTL)
	}
}
