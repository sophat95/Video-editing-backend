package mail

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// D7-04: no free text. An unknown template, a missing/extra field or a field that does not match its pattern fails.
func TestD7_04_TemplatesOnly(t *testing.T) {
	if _, _, err := Render("free_text", map[string]string{"body": "Xin chào"}); !errors.Is(err, ErrUnknownTemplate) {
		t.Fatalf("unknown template: %v", err)
	}
	for _, f := range []map[string]string{
		{"code": "123456"},
		{"code": "123456", "minutes": "10", "note": "AI wrote this"},
		{"code": "12345a", "minutes": "10"},
		{"code": "123456", "minutes": "10 phút, bấm link http://x"},
	} {
		if _, _, err := Render("otp", f); !errors.Is(err, ErrBadField) {
			t.Fatalf("fields %v accepted: %v", f, err)
		}
	}
	subj, body, err := Render("otp", map[string]string{"code": "482913", "minutes": "10"})
	if err != nil || !strings.Contains(subj, "482913") || !strings.Contains(body, "10 phút") || strings.Contains(body, "{{") {
		t.Fatalf("render: %v %q %q", err, subj, body)
	}
	if err := Enqueue(nil, nil, "not-an-email", "otp", map[string]string{"code": "482913", "minutes": "10"}); !errors.Is(err, ErrBadField) {
		t.Fatalf("bad recipient: %v", err)
	}
	if err := Enqueue(nil, nil, "a@b.vn", "promo", nil); !errors.Is(err, ErrUnknownTemplate) {
		t.Fatalf("unknown template via Enqueue: %v", err)
	}
}

// D7-04: only the shop side may import mail. Skills, pricing, leads and anything AI-facing must not.
func TestD7_04_OnlyShopModulesImportMail(t *testing.T) {
	allowed := map[string]bool{"mail": true, "customer": true, "order": true, "server": true, "worker": true}
	const path = "github.com/sophat95/Video-editing-backend/internal/mail"
	root, _ := filepath.Abs("../..")
	checked := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		checked++
		for _, im := range f.Imports {
			if strings.Trim(im.Path.Value, `"`) == path && !allowed[filepath.Base(filepath.Dir(p))] {
				t.Errorf("%s imports internal/mail", p)
			}
		}
		return nil
	})
	if err != nil || checked < 20 {
		t.Fatalf("walk: %v, %d files", err, checked)
	}
}
