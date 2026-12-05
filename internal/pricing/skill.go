package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

// Querier is satisfied by pgx.Tx and *pgxpool.Pool.
type Querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

const cardCols = `id::text, name, niche, unit, price_low::float8, price_high::float8, standard_desc, pro_desc, standard_days, pro_days,
	rush_rate::float8, revision_fee::float8, free_revisions, to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')`

func scanCard(row pgx.Row) (*RateCard, error) {
	c := &RateCard{}
	var upd string
	err := row.Scan(&c.ID, &c.Name, &c.Niche, &c.Unit, &c.PriceLow, &c.PriceHigh, &c.StandardDesc, &c.ProDesc, &c.StandardDays, &c.ProDays,
		&c.RushRate, &c.RevisionFee, &c.FreeRevisions, &upd)
	if err != nil {
		return nil, err
	}
	c.UpdatedAt = &upd
	return c, nil
}

// CardForNiche returns the package mapped to a niche, or nil (E4: no standard price for it).
func CardForNiche(ctx context.Context, q Querier, niche string) (*RateCard, error) {
	c, err := scanCard(q.QueryRow(ctx, `SELECT `+cardCols+` FROM rate_cards WHERE niche = $1`, niche))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func LinksForNiche(ctx context.Context, q Querier, niche string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT url FROM portfolio_links WHERE niche = $1 ORDER BY created_at DESC LIMIT 3`, niche)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Report is the Gate 2 payload: the common report shape plus what the decision needs.
type Report struct {
	skills.Report
	NeedsManualPrice bool     `json:"needs_manual_price"`
	Unit             string   `json:"unit"`
	Tiers            []Tier   `json:"tiers"`
	Draft            string   `json:"draft"`
	Package          string   `json:"package_name,omitempty"`
	Reason           string   `json:"standard_reason,omitempty"`
	ClientBudget     *float64 `json:"client_budget_usd"`
}

// Skill runs Skill 02 inside the worker's job transaction and stores the proposal of this attempt.
type Skill struct{ Drafter Drafter }

func (s Skill) Run(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (any, []skills.Usage, error) {
	drafter := s.Drafter
	if drafter == nil {
		drafter = TemplateDrafter{}
	}
	card, err := CardForNiche(ctx, tx, in.Niche)
	if err != nil {
		return nil, nil, err
	}
	var notices []map[string]any
	if card != nil {
		if missing := card.Validate(); len(missing) > 0 { // E3: never guess a price from a broken card
			notices = append(notices, notice("Bảng giá thiếu dữ liệu (E3)", fmt.Sprintf("Gói %q thiếu: %s. Sếp bổ sung ở màn Bảng giá giúp em; lần này sếp nhập giá tay.", card.Name, strings.Join(missing, ", "))))
			card = nil
		}
	} else {
		notices = append(notices, notice("Chưa có giá chuẩn (E4)", fmt.Sprintf("Ngách %s chưa có gói giá. Em không tự đặt giá: sếp nhập giá tay khi chốt gói giúp em.", in.Niche)))
	}
	var budget *float64
	if in.BudgetUSD > 0 {
		b := in.BudgetUSD
		budget = &b
	}
	standard, reason := 0.0, ""
	unit := "video"
	if card != nil {
		standard, reason = ChooseStandard(*card, budget)
		unit = card.Unit
	}
	tiers := Tiers(card, standard, budget)
	links, err := LinksForNiche(ctx, tx, in.Niche)
	if err != nil {
		return nil, nil, err
	}
	if len(links) == 0 {
		notices = append(notices, notice("Thiếu link portfolio (E6)", "Ngách "+in.Niche+" chưa có link portfolio. Nháp để trống chỗ link; sếp thêm ở màn Bảng giá và portfolio."))
	}
	var problem string
	_ = tx.QueryRow(ctx, `SELECT description FROM leads WHERE project_id = $1`, projectID).Scan(&problem)
	di := DraftInput{Client: in.Client, Niche: in.Niche, Job: in.Job, Problem: problem, Links: links, StandardDays: 5, FreeRevisions: 2, RevisionFee: 40,
		ChangeNote: in.ChangeNote, Attempt: in.Attempt}
	if card != nil {
		di.StandardDays, di.FreeRevisions, di.RevisionFee = card.StandardDays, card.FreeRevisions, card.RevisionFee
	}
	draft, usage, err := drafter.Draft(ctx, di)
	if err != nil {
		return nil, usage, err
	}

	rep := Report{NeedsManualPrice: card == nil, Unit: unit, Tiers: tiers, Draft: draft, Reason: reason, ClientBudget: budget}
	rep.Question = "Sếp chốt phương án giá nào và có cần tinh chỉnh câu chữ nào trong Proposal trước khi xuất bản để sếp gửi cho khách không ạ?"
	rep.ApproveLabel = "Chốt gói"
	rep.OptionCount = len(tiers)
	pkg := "Chưa có gói giá"
	if card != nil {
		pkg = card.Name
		rep.Package = card.Name
	}
	budgetLabel := "Chưa ghi"
	if budget != nil {
		budgetLabel = USD(*budget)
	}
	rows := [][]string{}
	opts := []skills.Option{}
	for i, t := range tiers {
		price := PriceLabel(t.Price, unit)
		rows = append(rows, []string{fmt.Sprintf("%d. %s", i+1, t.Name), price, t.Includes, t.Delivery, t.Budget})
		lines := []string{t.Includes, "Giao: " + t.Delivery, t.Budget}
		if t.Price == nil {
			lines = append(lines, "Sếp nhập giá tay khi chốt")
		}
		opts = append(opts, skills.Option{Title: fmt.Sprintf("%d. %s · %s", i+1, t.Name, price), Lines: lines})
	}
	sec := []skills.Section{{Type: "kv", Title: "Dự án", Rows: [][]string{{"Dự án", in.Code}, {"Khách", in.Client}, {"Job", in.Job}, {"Ngách", in.Niche}, {"Gói", pkg}, {"Ngân sách khách", budgetLabel}}}}
	for _, n := range notices {
		sec = append(sec, skills.Section{Type: "notice", Title: n["title"].(string), Text: n["text"].(string)})
	}
	sec = append(sec, skills.Section{Type: "table", Title: "Phương án giá", Cols: []string{"Phương án", "Giá", "Bao gồm", "Thời gian giao", "So với ngân sách khách"}, Rows: rows})
	if reason != "" {
		sec = append(sec, skills.Section{Type: "text", Title: "Cách tính", Text: fmt.Sprintf("Standard: %s. Pro: giữa Standard và trần gói. Rush 24h: Standard + %g%%. Giá tính bằng code, không do AI đặt.", reason, card.RushRate*100)})
	}
	fee, free := 40.0, 2
	if card != nil {
		fee, free = card.RevisionFee, card.FreeRevisions
	}
	sec = append(sec,
		skills.Section{Type: "text", Title: "Điều khoản sửa", Text: fmt.Sprintf("%d lần sửa miễn phí, từ lần %d: %s/lần.", free, free+1, USD(fee))},
		skills.Section{Type: "options", Title: "Chọn gói", Options: opts},
		skills.Section{Type: "draft", Title: "Nháp proposal (sếp sửa trực tiếp, rồi tự gửi khách)", Text: draft},
	)
	rep.Sections = sec
	rep.Report = skills.Decorate(rep.Report, in)

	tiersJSON, _ := json.Marshal(tiers)
	var cardID any
	if card != nil {
		cardID = card.ID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO proposals (project_id, attempt, rate_card_id, tiers, draft, needs_manual_price) VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (project_id, attempt) DO UPDATE SET rate_card_id = EXCLUDED.rate_card_id, tiers = EXCLUDED.tiers, draft = EXCLUDED.draft,
		needs_manual_price = EXCLUDED.needs_manual_price`, projectID, in.Attempt, cardID, tiersJSON, draft, card == nil); err != nil {
		return nil, usage, err
	}
	return rep, usage, nil
}

func notice(title, text string) map[string]any { return map[string]any{"title": title, "text": text} }
