package pricing

import (
	"context"
	"strings"
	"testing"
)

var realEstate = RateCard{Name: "Real Estate 3D/VFX", Unit: "video", PriceLow: 250, PriceHigh: 600, StandardDays: 5, ProDays: 7, RushRate: 0.35, RevisionFee: 40, FreeRevisions: 2}

func fp(v float64) *float64 { return &v }

// D5-01 / AC-01: Real Estate, Standard $400 → Rush $540, Pro within $400-$600.
func TestD5_01_RealEstateTiers(t *testing.T) {
	tiers := Tiers(&realEstate, 400, nil)
	if len(tiers) != 3 || tiers[0].Name != "Standard" || tiers[1].Name != "Pro" || tiers[2].Name != "Rush 24h" {
		t.Fatalf("BR-01 needs exactly Standard, Pro, Rush 24h: %+v", tiers)
	}
	if *tiers[2].Price != 540 {
		t.Fatalf("Rush = %v, want 540", *tiers[2].Price)
	}
	if p := *tiers[1].Price; p < 400 || p > 600 || p <= *tiers[0].Price {
		t.Fatalf("Pro = %v, want above Standard and within 400-600", p)
	}
}

func TestStandardStaysInRange(t *testing.T) {
	ui := RateCard{Name: "SaaS", Unit: "video", PriceLow: 800, PriceHigh: 2200, RushRate: 0.35, StandardDays: 5, ProDays: 7}
	for _, b := range []*float64{nil, fp(10), fp(450), fp(1500), fp(100000)} {
		for _, c := range []RateCard{realEstate, ui} {
			std, reason := ChooseStandard(c, b)
			pro := Pro(c, std)
			if std < c.PriceLow || std > c.PriceHigh || pro < std || pro > c.PriceHigh || reason == "" {
				t.Fatalf("%s budget %v: std %v pro %v (BR-03)", c.Name, b, std, pro)
			}
		}
	}
}

func TestBudgetCheckE7(t *testing.T) {
	if got := BudgetCheck(540, fp(400)); got != "Vượt $140" {
		t.Fatal(got)
	}
	if BudgetCheck(300, fp(400)) != "Trong ngân sách" || BudgetCheck(300, nil) != "Khách chưa ghi ngân sách" {
		t.Fatal("budget labels")
	}
}

// D5-02 / AC-02, BR-06: no package → no price anywhere.
func TestD5_02_NoCardNoPrice(t *testing.T) {
	for _, tier := range Tiers(nil, 0, fp(500)) {
		if tier.Price != nil || PriceLabel(tier.Price, "video") != "Chưa có giá chuẩn" {
			t.Fatalf("a price was set without a rate card: %+v", tier)
		}
	}
}

func TestValidateE3(t *testing.T) {
	bad := RateCard{Name: "x", Unit: "video", PriceLow: 500, PriceHigh: 100, StandardDays: 5, ProDays: 7}
	if m := bad.Validate(); len(m) == 0 || !strings.Contains(strings.Join(m, ","), "giá cao") {
		t.Fatalf("missing price_high not caught: %v", m)
	}
	if m := realEstate.Validate(); len(m) != 0 {
		t.Fatalf("valid card flagged: %v", m)
	}
}

func TestTemplateDraft(t *testing.T) {
	d, _, err := TemplateDrafter{}.Draft(context.Background(), DraftInput{Client: "Harbor Homes", Niche: "Real Estate", Job: "Drone flythrough for 4 listings",
		Problem: "Drone footage of four villas is shot. Need cinematic edits.", StandardDays: 5, FreeRevisions: 2, RevisionFee: 40})
	if err != nil || !strings.Contains(d, PricePlaceholder) || !strings.Contains(d, "Drone footage of four villas is shot") || !strings.Contains(d, "thiếu link portfolio") {
		t.Fatalf("draft: %v\n%s", err, d)
	}
	if n := len(strings.Fields(d)); n > 200 {
		t.Fatalf("draft has %d words, default limit 200 (Q-03)", n)
	}
}
