package order

import (
	"strings"
	"testing"
	"time"
)

func TestExtractCode(t *testing.T) {
	cases := map[string]string{
		"MBVCB.3278 CAO1234 chuyen tien": "CAO1234",
		"cao1234":                        "CAO1234",
		"IBFT CAO 1234 mua glow":         "CAO1234",
		"thanh toan don hang":            "",
		"CAO12 qua ngan":                 "",
	}
	for in, want := range cases {
		if got := ExtractCode(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if ExtractCode("", "noi dung CAO5678") != "CAO5678" {
		t.Error("code field empty: content must be read (playbook: code or content)")
	}
}

func TestSignature(t *testing.T) {
	body := []byte(`{"id":1,"transferAmount":390000}`)
	now := time.Unix(1_800_000_000, 0)
	ts := "1800000000"
	sig := Sign("whsec_abc", ts, body)
	if !strings.HasPrefix(sig, "sha256=") || !VerifySignature("whsec_abc", sig, ts, body, now) {
		t.Fatal("valid signature refused")
	}
	for name, ok := range map[string]bool{
		"no secret": VerifySignature("", sig, ts, body, now),
		"secret w/o prefix (playbook: keep whsec_)": VerifySignature("abc", sig, ts, body, now),
		"body changed": VerifySignature("whsec_abc", sig, ts, []byte(`{"id":1,"transferAmount":990000}`), now),
		"stale":        VerifySignature("whsec_abc", sig, ts, body, now.Add(time.Hour)),
		"no timestamp": VerifySignature("whsec_abc", sig, "", body, now),
	} {
		if ok {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestQRAndVND(t *testing.T) {
	if (Bank{}).QRURL(390000, "CAO1234") != "" {
		t.Fatal("no bank configured must give no QR")
	}
	u := Bank{Code: "MB", AccountNo: "0123456789", AccountName: "NGUYEN VAN A"}.QRURL(390000, "CAO1234")
	if u != "https://img.vietqr.io/image/MB-0123456789-compact2.png?accountName=NGUYEN+VAN+A&addInfo=CAO1234&amount=390000" {
		t.Fatal(u)
	}
	for n, want := range map[int64]string{390000: "390.000", 1290000: "1.290.000", 990: "990", 1000: "1.000"} {
		if VND(n) != want {
			t.Errorf("%d: %s", n, VND(n))
		}
	}
}
