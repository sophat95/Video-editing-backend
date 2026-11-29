package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/pricing"
)

// finalizeProposal is QT-03 step 12-13 inside the Gate 2 decision transaction: price of the chosen package
// (or the CEO's manual price, E4), final text, file in MinIO 05_delivery/proposal_final.md. Nothing is sent
// to anyone (BR-07, D5-03). It returns the package label stored on the project.
func (s *Service) finalizeProposal(ctx context.Context, tx pgx.Tx, p *Project, attempt, opt int, in DecisionInput) (string, error) {
	var propID uuid.UUID
	var tiersJSON []byte
	var draft, unit string
	var needsManual bool
	err := tx.QueryRow(ctx, `SELECT pr.id, pr.tiers, pr.draft, pr.needs_manual_price, COALESCE(rc.unit, 'video') FROM proposals pr
		LEFT JOIN rate_cards rc ON rc.id = pr.rate_card_id WHERE pr.project_id = $1 AND pr.attempt = $2 FOR UPDATE OF pr`, p.ID, attempt).
		Scan(&propID, &tiersJSON, &draft, &needsManual, &unit)
	if errors.Is(err, pgx.ErrNoRows) { // report made by the fake Skill 02 (before wave 5): keep the old behaviour
		rid, err := s.reportID(ctx, tx, p.ID, attempt)
		if err != nil {
			return "", err
		}
		return optionTitle(ctx, tx, rid, opt)
	}
	if err != nil {
		return "", err
	}
	var tiers []pricing.Tier
	if err := json.Unmarshal(tiersJSON, &tiers); err != nil || opt >= len(tiers) {
		return "", ErrOptionRequired
	}
	t := tiers[opt]
	price, manual := 0.0, false
	switch {
	case in.ManualPriceUSD != nil:
		v := *in.ManualPriceUSD
		if math.IsNaN(v) || v <= 0 || v > maxBudgetUSD {
			return "", ErrBadProposal
		}
		price, manual = math.Round(v*100)/100, true
	case t.Price != nil && !needsManual:
		price = *t.Price
	default:
		return "", ErrPriceNotDefined
	}
	text := strings.TrimSpace(in.ProposalText)
	if text == "" {
		text = draft
	}
	if len([]rune(text)) > 20000 {
		return "", ErrBadProposal
	}
	priceLabel := pricing.PriceLabel(&price, unit)
	text = strings.ReplaceAll(text, pricing.PricePlaceholder, priceLabel)
	key := fmt.Sprintf("projects/%s/05_delivery/proposal_final.md", p.Code)
	label := fmt.Sprintf("%s · %s", t.Name, priceLabel)
	if manual {
		label += " (giá nhập tay)"
	}
	if s.Store == nil {
		return "", ErrStoreFailed
	}
	file := fmt.Sprintf("# Proposal - %s\n\n- Gói: %s\n- Giá: %s\n- Chốt lúc: %s\n\n---\n\n%s\n", p.Code, t.Name, priceLabel, time.Now().UTC().Format(time.RFC3339), text)
	if err := s.Store.Put(ctx, key, []byte(file), "text/markdown; charset=utf-8"); err != nil {
		return "", ErrStoreFailed
	}
	if _, err := tx.Exec(ctx, `UPDATE proposals SET final = $2, package = $3, price_usd = $4, manual_price = $5, s3_key = $6, finalized_at = NOW() WHERE id = $1`,
		propID, text, t.Name, price, manual, key); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("Lưu proposal cuối: gói %s, %s. File %s. Không gửi gì cho khách: sếp tự gửi.", t.Name, priceLabel, key)
	if err := event(ctx, tx, p.ID, "proposal_final", "ceo", msg, map[string]any{"package": t.Name, "price_usd": price, "manual_price": manual, "s3_key": key}); err != nil {
		return "", err
	}
	return label, nil
}

func (s *Service) reportID(ctx context.Context, tx pgx.Tx, id uuid.UUID, attempt int) (uuid.UUID, error) {
	var rid uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM gate_reports WHERE project_id = $1 AND gate = 2 AND attempt = $2`, id, attempt).Scan(&rid)
	return rid, err
}

type Proposal struct {
	Attempt          int             `json:"attempt"`
	Tiers            json.RawMessage `json:"tiers"`
	Draft            string          `json:"draft"`
	NeedsManualPrice bool            `json:"needs_manual_price"`
	Final            *string         `json:"final"`
	Package          *string         `json:"package"`
	PriceUSD         *float64        `json:"price_usd"`
	ManualPrice      bool            `json:"manual_price"`
	S3Key            *string         `json:"s3_key"`
	FinalizedAt      *time.Time      `json:"finalized_at"`
	DownloadURL      string          `json:"download_url,omitempty"`
}

// LatestProposal returns the newest proposal of a project, or nil, with a presigned link to the final file.
func (s *Service) LatestProposal(ctx context.Context, id uuid.UUID) (*Proposal, error) {
	pr := &Proposal{}
	err := s.DB.QueryRow(ctx, `SELECT attempt, tiers, draft, needs_manual_price, final, package, price_usd::float8, manual_price, s3_key, finalized_at
		FROM proposals WHERE project_id = $1 ORDER BY (finalized_at IS NOT NULL) DESC, attempt DESC LIMIT 1`, id).
		Scan(&pr.Attempt, &pr.Tiers, &pr.Draft, &pr.NeedsManualPrice, &pr.Final, &pr.Package, &pr.PriceUSD, &pr.ManualPrice, &pr.S3Key, &pr.FinalizedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if pr.S3Key != nil && s.Store != nil {
		if u, err := s.Store.PresignGet(ctx, *pr.S3Key); err == nil {
			pr.DownloadURL = u
		}
	}
	return pr, nil
}
