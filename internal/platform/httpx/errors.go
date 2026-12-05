// Package httpx holds the single JSON error format used by every endpoint (architecture §16).
package httpx

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Retry   int    `json:"retry_after_seconds,omitempty"`
}

func (e *Error) Error() string { return e.Code }

func New(status int, code, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

var (
	ErrInvalidCredentials = New(http.StatusUnauthorized, "INVALID_CREDENTIALS", "Email hoặc mật khẩu không đúng.")
	ErrTokenExpired       = New(http.StatusUnauthorized, "TOKEN_EXPIRED", "Phiên đã hết hạn.")
	ErrTokenInvalid       = New(http.StatusUnauthorized, "TOKEN_INVALID", "Phiên không hợp lệ.")
	ErrReuseDetected      = New(http.StatusUnauthorized, "REUSE_DETECTED", "Phát hiện dùng lại phiên. Mọi phiên đã bị thu hồi.")
	ErrMFACode            = New(http.StatusUnauthorized, "INVALID_MFA_CODE", "Mã không đúng.")
	ErrMFASetupRequired   = New(http.StatusForbidden, "MFA_SETUP_REQUIRED", "Cần bật xác thực 2 bước trước.")
	ErrReauthRequired     = New(http.StatusUnauthorized, "REAUTH_REQUIRED", "Cần đăng nhập lại.")
	ErrNotFound           = New(http.StatusNotFound, "NOT_FOUND", "Không tìm thấy.")
	ErrBadRequest         = New(http.StatusBadRequest, "BAD_REQUEST", "Dữ liệu gửi lên không hợp lệ.")
	ErrConflict           = New(http.StatusConflict, "CONFLICT", "Trạng thái không cho phép thao tác này.")
	ErrInternal           = New(http.StatusInternalServerError, "INTERNAL", "Lỗi hệ thống.")
)

func RateLimited(retry int) *Error {
	return &Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "Thử quá nhiều lần. Vui lòng thử lại sau.", Retry: retry}
}

func LockedOut(retry int) *Error {
	return &Error{Status: http.StatusLocked, Code: "LOCKED_OUT", Message: "Tài khoản tạm khóa do nhập sai nhiều lần.", Retry: retry}
}

// Abort writes the error. Unknown errors become 500 without leaking details.
func Abort(c *gin.Context, err error) {
	var e *Error
	if !errors.As(err, &e) {
		_ = c.Error(err)
		e = ErrInternal
	}
	if e.Retry > 0 {
		c.Header("Retry-After", strconv.Itoa(e.Retry))
	}
	c.AbortWithStatusJSON(e.Status, gin.H{"error": e})
}
