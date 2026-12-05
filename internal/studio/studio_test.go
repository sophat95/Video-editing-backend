package studio

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{"Glow Text Pack": "glow-text-pack", "Bộ LUT Đà Lạt ánh sáng": "bo-lut-da-lat-anh-sang", "  A  ": "san-pham-a"} {
		if got := slugify(in); got != want {
			t.Fatalf("%q → %q want %q", in, got, want)
		}
	}
}

func TestAllowed(t *testing.T) {
	if !Allowed(1, "select_option") || Allowed(1, "approve") || !Allowed(2, "approve") || Allowed(5, "cancel") || !Allowed(5, "approve") {
		t.Fatal("gate actions")
	}
}

// D15-01: third-party candidates never become a card and are listed with the reason; playbooks add a course card.
func TestS1Report(t *testing.T) {
	var cands []Candidate
	_ = json.Unmarshal([]byte(`[{"folder":"D:\\P\\glow","name":"glow text pack","type":"plugin","software":"After Effects"},
		{"folder":"D:\\P\\promo","name":"promo pack","type":"template","third_party":[{"file":"Envato License.txt","reason":"giấy phép của bên bán: Envato"}]}]`), &cands)
	rep, cards := S1Report(cands, 4, "", false)
	if len(cards) != 2 || cards[0].Type != "plugin" || cards[0].PriceVND != 390000 || cards[1].Type != "course" || rep.OptionCount != 2 {
		t.Fatalf("cards %+v", cards)
	}
	b, _ := json.Marshal(rep)
	if !strings.Contains(string(b), "promo pack") || !strings.Contains(string(b), "giấy phép của bên bán: Envato") || !strings.Contains(string(b), "390.000đ") {
		t.Fatalf("report %s", b)
	}
	for _, c := range cards {
		if c.Name == "promo pack" {
			t.Fatal("third-party candidate offered")
		}
	}
}

func TestS2ReportFlagsMissingEvalsAndVersion(t *testing.T) {
	var r PackageResult
	_ = json.Unmarshal([]byte(`{"zip":{"name":"x-v1.0.0.zip","key":"studio/x/x-v1.0.0.zip","size_bytes":2048,"sha256":"ab"},"tests":[{"name":"eval 1: a","ok":true}]}`), &r)
	b, _ := json.Marshal(S2Report(Item{Name: "X", Type: "skill"}, r, ""))
	if !strings.Contains(string(b), "Chưa đủ 3 eval (BR-10)") {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(S2Report(Item{Name: "Y", Type: "plugin"}, r, ""))
	if !strings.Contains(string(b), "Chưa chạy thử trên After Effects / Premiere (BR-09)") {
		t.Fatalf("%s", b)
	}
}
