// Package agent talks to the Electron agent on the CEO's editing PC (architecture §1, §8): pairing with a one-time
// code, a revocable device token that can only take its jobs, long-poll job delivery with a lease, multipart uploads
// straight to MinIO (sha256 re-checked), and the agent-side security audit (E6). A device token never reaches the CEO
// routes: those only accept the CEO JWT.
package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
	"github.com/sophat95/Video-editing-backend/internal/storage"
)

const (
	PairingTTL   = 10 * time.Minute
	OnlineWindow = 90 * time.Second // a device polling at least every ~30 s counts as online
	LeaseTTL     = 15 * time.Minute // a taken job comes back to the queue if the agent goes silent
	MaxWait      = 30 * time.Second // long-poll ceiling (under nginx proxy_read_timeout 60 s)
	PartSize     = 8 << 20          // multipart part size; S3 minimum is 5 MiB
	MaxUpload    = 20 << 30         // 20 GiB per file
	TokenPrefix  = "agt_"
)

var (
	ErrPairing      = httpx.New(http.StatusBadRequest, "INVALID_PAIRING_CODE", "Mã ghép đôi sai, đã dùng hoặc đã hết hạn. Tạo mã mới trên web.")
	ErrDeviceAuth   = httpx.New(http.StatusUnauthorized, "DEVICE_UNAUTHORIZED", "Máy dựng chưa ghép đôi hoặc đã bị thu hồi.")
	ErrJobNotFound  = httpx.New(http.StatusNotFound, "AGENT_JOB_NOT_FOUND", "Không tìm thấy job.")
	ErrJobState     = httpx.New(http.StatusConflict, "AGENT_JOB_STATE", "Job không ở trạng thái cho phép thao tác này.")
	ErrUploadState  = httpx.New(http.StatusConflict, "UPLOAD_STATE", "Upload không còn chờ hoàn tất.")
	ErrShaMismatch  = httpx.New(http.StatusConflict, "SHA256_MISMATCH", "File trên kho không khớp sha256 hoặc kích thước. Đã xoá, agent upload lại.")
	ErrBadInput     = httpx.New(http.StatusBadRequest, "INVALID_INPUT", "Dữ liệu không hợp lệ.")
	ErrDevice       = httpx.New(http.StatusNotFound, "DEVICE_NOT_FOUND", "Không tìm thấy máy dựng.")
	ErrProject      = httpx.New(http.StatusNotFound, "PROJECT_NOT_FOUND", "Không tìm thấy dự án.")
	ErrStoreFailure = httpx.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho file đang lỗi, thử lại sau.")
	ErrFileNotFound = httpx.New(http.StatusNotFound, "FILE_NOT_FOUND", "Không có file này trên kho.")
)

// Store is the artifacts bucket (storage.Client).
type Store interface {
	CreateMultipart(ctx context.Context, key, contentType string) (string, error)
	PresignPart(ctx context.Context, key, uploadID string, part int32) (string, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []storage.Part) error
	AbortMultipart(ctx context.Context, key, uploadID string) error
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Delete(ctx context.Context, key string) error
}

func hashSecret(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// pairingAlphabet has no 0/O/1/I so the CEO can type the code without mistakes.
const pairingAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func pairingCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 8)
	for i, v := range b {
		out[i] = pairingAlphabet[int(v)%len(pairingAlphabet)]
	}
	return string(out[:4]) + "-" + string(out[4:]), nil
}

func normalizeCode(c string) string {
	c = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(c), " ", ""))
	if len(c) == 8 {
		c = c[:4] + "-" + c[4:]
	}
	return c
}

// Subdirectories of a project folder (QT-01 §10); an upload names one of them.
var ProjectDirs = []string{"01_brief", "02_assets", "03_build", "04_exports", "05_delivery"}

// validDir: one of the 5 project folders, optionally with one plain subfolder (02_assets/previews).
func validDir(d string) bool {
	top, sub, hasSub := strings.Cut(d, "/")
	if hasSub && !subDir.MatchString(sub) {
		return false
	}
	for _, x := range ProjectDirs {
		if x == top {
			return true
		}
	}
	return false
}

var subDir = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

var studioSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// safeName keeps a file name to [A-Za-z0-9._-], no leading dot.
func safeName(n string) string {
	n = strings.TrimSpace(n)
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	var b strings.Builder
	for _, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 120 {
		out = out[len(out)-120:]
	}
	return out
}
