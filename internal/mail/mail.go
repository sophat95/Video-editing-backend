// Package mail is the transactional email outbox (QT-08 BR-12). Callers pass a template code and fields; each
// field is checked against a pattern, so no free text (and nothing an AI wrote) can reach a customer. Only the
// shop modules import this package (see guard_test.go); the worker sends.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Template struct {
	Subject string
	Body    string
	Fields  map[string]*regexp.Regexp
}

// Templates is the complete list. Order confirmation and download links arrive with waves 8-9.
var Templates = map[string]Template{
	"otp": {
		Subject: "Mã đăng nhập Creative Agency OS: {{code}}",
		Body: "Xin chào,\n\nMã đăng nhập của bạn là: {{code}}\nMã có hiệu lực trong {{minutes}} phút và chỉ dùng được một lần.\n\n" +
			"Nếu bạn không yêu cầu mã này, hãy bỏ qua email.\n\nCreative Agency OS",
		Fields: map[string]*regexp.Regexp{"code": regexp.MustCompile(`^[0-9]{6}$`), "minutes": regexp.MustCompile(`^[0-9]{1,3}$`)},
	},
}

var (
	ErrUnknownTemplate = errors.New("mail: unknown template")
	ErrBadField        = errors.New("mail: missing or invalid field")
	emailRe            = regexp.MustCompile(`^[^@\s<>"',;]+@[^@\s<>"',;]+\.[^@\s<>"',;]+$`)
)

// Render fills a template; every declared field must be present and match, no extra field is accepted.
func Render(code string, fields map[string]string) (subject, body string, err error) {
	t, ok := Templates[code]
	if !ok {
		return "", "", fmt.Errorf("%w: %q", ErrUnknownTemplate, code)
	}
	if len(fields) != len(t.Fields) {
		return "", "", ErrBadField
	}
	subject, body = t.Subject, t.Body
	for k, re := range t.Fields {
		v, ok := fields[k]
		if !ok || !re.MatchString(v) {
			return "", "", fmt.Errorf("%w: %s", ErrBadField, k)
		}
		subject = strings.ReplaceAll(subject, "{{"+k+"}}", v)
		body = strings.ReplaceAll(body, "{{"+k+"}}", v)
	}
	return subject, body, nil
}

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Enqueue checks the template and fields now (so a bad call fails at the caller), then stores the mail for the worker.
func Enqueue(ctx context.Context, db Execer, to, template string, fields map[string]string) error {
	if !emailRe.MatchString(to) || len(to) > 254 {
		return fmt.Errorf("%w: to", ErrBadField)
	}
	if _, _, err := Render(template, fields); err != nil {
		return err
	}
	payload, _ := json.Marshal(fields)
	_, err := db.Exec(ctx, `INSERT INTO mail_outbox (to_email, template, payload) VALUES ($1, $2, $3)`, to, template, payload)
	return err
}

var _ Execer = (pgx.Tx)(nil)
