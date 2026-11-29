// Package pricing is Skill 02 (QT-03): the 3 prices are computed by code, never by the AI (§15), the
// proposal draft comes from a Drafter (template now, Claude in M5.3), and Gate 2 is presented like any Gate.
package pricing

import (
	"fmt"
	"math"
	"strings"
)

type RateCard struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Niche         *string  `json:"niche"`
	Unit          string   `json:"unit"` // video | month
	PriceLow      float64  `json:"price_low"`
	PriceHigh     float64  `json:"price_high"`
	StandardDesc  string   `json:"standard_desc"`
	ProDesc       string   `json:"pro_desc"`
	StandardDays  int      `json:"standard_days"`
	ProDays       int      `json:"pro_days"`
	RushRate      float64  `json:"rush_rate"`
	RevisionFee   float64  `json:"revision_fee"`
	FreeRevisions int      `json:"free_revisions"`
	UpdatedAt     *string  `json:"updated_at,omitempty"`
	Missing       []string `json:"-"`
}

// Validate lists the missing or broken fields (E3): Skill 02 then refuses to set a price.
func (c RateCard) Validate() []string {
	var m []string
	if strings.TrimSpace(c.Name) == "" {
		m = append(m, "tên gói")
	}
	if c.Unit != "video" && c.Unit != "month" {
		m = append(m, "đơn vị tính")
	}
	if c.PriceLow <= 0 {
		m = append(m, "giá thấp")
	}
	if c.PriceHigh < c.PriceLow || c.PriceHigh <= 0 {
		m = append(m, "giá cao")
	}
	if c.RushRate < 0 {
		m = append(m, "hệ số Rush")
	}
	if c.StandardDays < 1 || c.ProDays < 1 {
		m = append(m, "số ngày giao")
	}
	return m
}

type Tier struct {
	Name     string   `json:"name"`
	Price    *float64 `json:"price"` // nil = no standard price (E4): the CEO enters it
	Includes string   `json:"includes"`
	Delivery string   `json:"delivery"`
	Budget   string   `json:"budget_check"`
}

var TierNames = []string{"Standard", "Pro", "Rush 24h"}

func round10(v float64) float64 { return math.Round(v/10) * 10 }

// ChooseStandard picks the Standard price inside the package range (BR-03, GD-01) and says why.
// Q-02 (when to go low or high) is open: with a client budget per unit, 90% of it, kept in the lower 60%
// of the range so Pro still fits above it; without one, 30% into the range.
func ChooseStandard(c RateCard, budget *float64) (float64, string) {
	span := c.PriceHigh - c.PriceLow
	top := c.PriceLow + 0.6*span
	if budget != nil && *budget > 0 {
		v := math.Min(math.Max(round10(*budget*0.9), c.PriceLow), round10(top))
		v = math.Max(v, c.PriceLow)
		return v, fmt.Sprintf("90%% ngân sách khách (%s), giữ trong %s-%s", USD(*budget), USD(c.PriceLow), USD(top))
	}
	return math.Max(round10(c.PriceLow+0.3*span), c.PriceLow), fmt.Sprintf("khách chưa ghi ngân sách: mức 30%% khoảng %s-%s", USD(c.PriceLow), USD(c.PriceHigh))
}

// Pro is above Standard and never over the ceiling (step 5, BR-03).
func Pro(c RateCard, standard float64) float64 {
	return math.Min(c.PriceHigh, math.Max(standard, round10(standard+(c.PriceHigh-standard)/2)))
}

// Rush is Standard + rush_rate (BR-04, GD-02), to the dollar: $400 → $540.
func Rush(c RateCard, standard float64) float64 { return math.Round(standard * (1 + c.RushRate)) }

// Tiers builds BR-01's exactly three options. card == nil means no package for the niche (E4, BR-06).
func Tiers(c *RateCard, standard float64, budget *float64) []Tier {
	sd, pd := 5, 7
	stdDesc, proDesc := "", ""
	if c != nil {
		sd, pd, stdDesc, proDesc = c.StandardDays, c.ProDays, c.StandardDesc, c.ProDesc
	}
	out := []Tier{
		{Name: "Standard", Includes: stdDesc, Delivery: fmt.Sprintf("%d ngày", sd)},
		{Name: "Pro", Includes: proDesc, Delivery: fmt.Sprintf("%d ngày", pd)},
		{Name: "Rush 24h", Includes: "Như Standard, giao trong 24 giờ", Delivery: "24 giờ"},
	}
	if c == nil {
		for i := range out {
			out[i].Budget = "-"
		}
		return out
	}
	prices := []float64{standard, Pro(*c, standard), Rush(*c, standard)}
	for i := range out {
		p := prices[i]
		out[i].Price = &p
		out[i].Budget = BudgetCheck(p, budget)
	}
	return out
}

// BudgetCheck is step 8 / E7: the client budget is compared with the unit price.
func BudgetCheck(price float64, budget *float64) string {
	if budget == nil || *budget <= 0 {
		return "Khách chưa ghi ngân sách"
	}
	if price > *budget {
		return "Vượt " + USD(price-*budget)
	}
	return "Trong ngân sách"
}

func PriceLabel(p *float64, unit string) string {
	if p == nil {
		return "Chưa có giá chuẩn"
	}
	return USD(*p) + " / " + map[string]string{"video": "video", "month": "tháng"}[unit]
}

func USD(v float64) string {
	n := int64(math.Round(v))
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "$" + s
}
