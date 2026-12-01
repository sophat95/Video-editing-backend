package project

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/gate"
	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

var ErrNothingToRetry = httpx.New(http.StatusConflict, "NOTHING_TO_RETRY", "Không có bước nào lỗi để chạy lại (Skill đang chạy hoặc đã trình báo cáo).")

type RetryInput struct {
	// Skill 03 E2/E3: the CEO corrects a path before running again. Empty = keep.
	FootagePath   string `json:"footage_path"`
	ReferencePath string `json:"reference_path"`
}

// Retry queues the failed Skill of the open Gate again (a file the agent could not read, an AI error...). Nothing
// runs while a job is still queued/waiting, and a Gate that already has its report is decided, not retried.
func (s *Service) Retry(ctx context.Context, id uuid.UUID, in RetryInput, who Actor) (*Project, error) {
	footage, ref := strings.TrimSpace(in.FootagePath), strings.TrimSpace(in.ReferencePath)
	for _, p := range []string{footage, ref} {
		if p != "" && (!absPath.MatchString(p) || strings.Contains(p, "..")) {
			return nil, ErrBadPath
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	p, err := scanProject(tx.QueryRow(ctx, `SELECT `+projectCols+projectFrom+` WHERE p.id = $1 FOR UPDATE OF p`, id))
	if err != nil {
		return nil, err
	}
	if p.Pending {
		return nil, ErrNothingToRetry
	}
	var kind, prevPayload string
	var attempt int
	err = tx.QueryRow(ctx, `SELECT kind, attempt, payload::text FROM jobs WHERE project_id = $1 ORDER BY created_at DESC LIMIT 1`, id).Scan(&kind, &attempt, &prevPayload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNothingToRetry
	}
	if err != nil {
		return nil, err
	}
	var status string
	_ = tx.QueryRow(ctx, `SELECT status FROM jobs WHERE project_id = $1 ORDER BY created_at DESC LIMIT 1`, id).Scan(&status)
	if status != "failed" || !gate.JobAllowed(kind, p.Status) {
		return nil, ErrNothingToRetry
	}
	if kind != "skill_03" && (footage != "" || ref != "") {
		return nil, ErrBadPath
	}
	if footage != "" || ref != "" {
		if _, err := tx.Exec(ctx, `UPDATE projects SET footage_path = COALESCE(NULLIF($2, ''), footage_path), reference_path = COALESCE(NULLIF($3, ''), reference_path),
			updated_at = NOW() WHERE id = $1`, id, footage, ref); err != nil {
			return nil, err
		}
	}
	var prev struct {
		ChangeNote string `json:"change_note"`
	}
	_ = json.Unmarshal([]byte(prevPayload), &prev)
	payload, _ := json.Marshal(map[string]any{"change_note": prev.ChangeNote})
	if _, err := tx.Exec(ctx, `INSERT INTO jobs (project_id, kind, attempt, payload) VALUES ($1,$2,$3,$4)`, id, kind, attempt, payload); err != nil {
		return nil, err
	}
	msg := "CEO chạy lại " + kind
	if footage != "" || ref != "" {
		msg += " với đường dẫn mới"
	}
	if err := event(ctx, tx, id, "retry", "ceo", msg+".", map[string]any{"kind": kind, "footage_path": footage, "reference_path": ref, "ip": who.IP}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// withImageURLs adds a short-lived download link to every report section that names a stored file (key).
func (s *Service) withImageURLs(ctx context.Context, payload json.RawMessage) json.RawMessage {
	if s.Store == nil || !strings.Contains(string(payload), `"key"`) {
		return payload
	}
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil {
		return payload
	}
	secs, _ := m["sections"].([]any)
	for _, x := range secs {
		sec, _ := x.(map[string]any)
		if sec == nil { // image (moodboard), audio (Gate 4 previews), text with a file (asset_list.md)
			continue
		}
		if key, _ := sec["key"].(string); key != "" {
			if u, err := s.Store.PresignGet(ctx, key); err == nil {
				sec["url"] = u
			}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return out
}
