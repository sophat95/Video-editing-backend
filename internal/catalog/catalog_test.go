package catalog

import (
	"strings"
	"testing"
)

// D6-02: slugs must be unique kebab-case (uniqueness is a DB index, see the integration test).
func TestD6_02_SlugKebabCase(t *testing.T) {
	for _, bad := range []string{"Glow-Text", "glow_text", "glow text", "-glow", "glow-", "glow--text", "gl", "gờ-text", strings.Repeat("a", 61)} {
		in := ProductInput{Slug: bad, Name: "x", Type: "plugin", PriceVND: 390000}
		if m := in.Validate(true); len(m) == 0 || !strings.Contains(m[0], "kebab-case") {
			t.Fatalf("slug %q accepted: %v", bad, m)
		}
	}
	ok := ProductInput{Slug: " glow-text-pack ", Name: "Glow Text Pack", Type: "plugin", PriceVND: 390000}
	if m := ok.Validate(true); len(m) != 0 || ok.Slug != "glow-text-pack" {
		t.Fatalf("valid input refused: %v", m)
	}
}

func TestProductInputLimits(t *testing.T) {
	in := ProductInput{Slug: "a-b-c", Name: "", Type: "ebook", PriceVND: 0, GroupLink: "javascript:alert(1)"}
	got := strings.Join(in.Validate(true), "|")
	for _, want := range []string{"loại sản phẩm", "tên sản phẩm", "giá", "link nhóm kín"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
}

func TestUploadInput(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	ok := UploadInput{Semver: "1.0.0", FileName: "glow-text-pack-v1.0.0.zip", SizeBytes: 10, SHA256: strings.ToUpper(sha), TestedOn: "AE 2024, 2025"}
	if m := ok.Validate("glow-text-pack", "plugin"); len(m) != 0 || ok.SHA256 != sha {
		t.Fatalf("valid upload refused: %v", m)
	}
	cases := map[string]UploadInput{
		"tên file":       {Semver: "1.0.0", FileName: "glow.zip", SizeBytes: 10, SHA256: sha, TestedOn: "AE"},
		"số phiên bản":   {Semver: "v1", FileName: "glow-text-pack-vv1.zip", SizeBytes: 10, SHA256: sha, TestedOn: "AE"},
		"kích thước":     {Semver: "1.0.0", FileName: "glow-text-pack-v1.0.0.zip", SizeBytes: MaxZipBytes + 1, SHA256: sha, TestedOn: "AE"},
		"sha256":         {Semver: "1.0.0", FileName: "glow-text-pack-v1.0.0.zip", SizeBytes: 10, SHA256: "abc", TestedOn: "AE"},
		"AE / Pr đã thử": {Semver: "1.0.0", FileName: "glow-text-pack-v1.0.0.zip", SizeBytes: 10, SHA256: sha},
	}
	for want, in := range cases {
		if m := strings.Join(in.Validate("glow-text-pack", "plugin"), "|"); !strings.Contains(m, want) {
			t.Fatalf("%s not caught: %s", want, m)
		}
	}
	lut := UploadInput{Semver: "2.1.0", FileName: "night-lut-v2.1.0.zip", SizeBytes: 10, SHA256: sha}
	if m := lut.Validate("night-lut", "template"); len(m) != 0 {
		t.Fatalf("tested_on is only required for plugins (BR-09): %v", m)
	}
	if ObjectKey("night-lut", "2.1.0") != "night-lut/night-lut-v2.1.0.zip" {
		t.Fatal(ObjectKey("night-lut", "2.1.0"))
	}
}
