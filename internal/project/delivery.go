package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

var (
	ErrBadDrafts        = httpx.New(http.StatusBadRequest, "INVALID_DRAFTS", "Nháp quá dài hoặc có mục không hợp lệ.")
	ErrReminderNotFound = httpx.New(http.StatusNotFound, "REMINDER_NOT_FOUND", "Không tìm thấy việc cần nhắc (hoặc đã xong).")
)

var draftKeys = []string{"delivery", "followup", "linkedin", "facebook", "x"}

// FollowUpAfter is QT-07 BR-05: the follow-up is for 48 hours after delivery.
const FollowUpAfter = 48 * time.Hour

// finalizeDelivery is QT-07 step 12 inside the Gate 6 approval: the CEO's edited drafts (or the ones presented)
// go to MinIO 05_delivery/, and the follow-up becomes a reminder due in 48 h on "Cần làm hôm nay". Nothing is
// sent or posted (BR-06, D14-05).
func (s *Service) finalizeDelivery(ctx context.Context, tx pgx.Tx, p *Project, payload json.RawMessage, edited map[string]string) error {
	var pl struct {
		Data struct {
			Drafts map[string]string `json:"drafts"`
			Master string            `json:"master"`
		} `json:"data"`
	}
	_ = json.Unmarshal(payload, &pl)
	final := map[string]string{}
	for k, v := range edited {
		ok := false
		for _, x := range draftKeys {
			ok = ok || k == x
		}
		if !ok || len([]rune(v)) > 10000 || strings.ContainsRune(v, 0) {
			return ErrBadDrafts
		}
	}
	if pl.Data.Drafts == nil { // simulated Skill 06 (no editing PC in dev): nothing to save
		return nil
	}
	for _, k := range draftKeys {
		final[k] = pl.Data.Drafts[k]
		if v := strings.TrimSpace(edited[k]); v != "" {
			final[k] = v
		}
	}
	if s.Store == nil {
		return ErrStoreFailed
	}
	at := time.Now().UTC().Format(time.RFC3339)
	files := map[string]string{
		"delivery_message.md": fmt.Sprintf("# Tin bàn giao - %s\n\nMaster: %s · chốt lúc %s · sếp tự gửi\n\n---\n\n%s\n", p.Code, pl.Data.Master, at, final["delivery"]),
		"followup_48h.md":     fmt.Sprintf("# Follow-up 48 giờ - %s\n\nGửi sau: %s\n\n---\n\n%s\n", p.Code, time.Now().Add(FollowUpAfter).UTC().Format(time.RFC3339), final["followup"]),
		"social_captions.md": fmt.Sprintf("# Caption case study - %s\n\nChưa được đăng nếu khách chưa cho phép (QT-07 Q-01).\n\n## LinkedIn\n\n%s\n\n## Facebook\n\n%s\n\n## X\n\n%s\n",
			p.Code, final["linkedin"], final["facebook"], final["x"]),
	}
	var keys []string
	for name, body := range files {
		key := fmt.Sprintf("projects/%s/05_delivery/%s", p.Code, name)
		if err := s.Store.Put(ctx, key, []byte(body), "text/markdown; charset=utf-8"); err != nil {
			return ErrStoreFailed
		}
		keys = append(keys, key)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reminders (project_id, kind, text, due_at) VALUES ($1, 'follow_up_48h', $2, NOW() + $3::interval)
		ON CONFLICT (project_id, kind) DO UPDATE SET text = EXCLUDED.text, due_at = EXCLUDED.due_at, done_at = NULL, done_by = NULL`,
		p.ID, final["followup"], fmt.Sprintf("%d seconds", int(FollowUpAfter.Seconds()))); err != nil {
		return err
	}
	return event(ctx, tx, p.ID, "delivery_final", "ceo", "Lưu bản cuối tin bàn giao, follow-up và caption vào 05_delivery. Follow-up hiện ở \"Cần làm hôm nay\" sau 48 giờ. Hệ thống không gửi tin, không đăng bài: sếp tự làm.",
		map[string]any{"keys": keys, "edited": len(edited)})
}

type Reminder struct {
	ID        uuid.UUID  `json:"id"`
	ProjectID uuid.UUID  `json:"project_id"`
	Code      string     `json:"project_code"`
	Client    string     `json:"client"`
	Kind      string     `json:"kind"`
	Text      string     `json:"text"`
	DueAt     time.Time  `json:"due_at"`
	DoneAt    *time.Time `json:"done_at"`
	Due       bool       `json:"due"`
}

// Reminders: due=true lists what is due now (Cần làm hôm nay, D14-06); otherwise every open reminder.
func (s *Service) Reminders(ctx context.Context, dueOnly bool) ([]Reminder, error) {
	rows, err := s.DB.Query(ctx, `SELECT r.id, r.project_id, p.code, p.client, r.kind, r.text, r.due_at, r.done_at, r.due_at <= NOW() FROM reminders r
		JOIN projects p ON p.id = r.project_id WHERE r.done_at IS NULL AND ($1 = false OR r.due_at <= NOW()) ORDER BY r.due_at LIMIT 200`, dueOnly)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Reminder])
}

// ReminderDone: the CEO sent the follow-up himself; the item leaves "Cần làm hôm nay".
func (s *Service) ReminderDone(ctx context.Context, id uuid.UUID, who Actor) error {
	var pid uuid.UUID
	err := s.DB.QueryRow(ctx, `UPDATE reminders SET done_at = NOW(), done_by = $2 WHERE id = $1 AND done_at IS NULL RETURNING project_id`, id, who.UserID).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrReminderNotFound
	}
	if err != nil {
		return err
	}
	return event(ctx, s.DB, pid, "reminder_done", "ceo", "CEO đánh dấu đã tự gửi follow-up 48 giờ.", map[string]any{"reminder_id": id, "ip": who.IP})
}
