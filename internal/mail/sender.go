package mail

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Sender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// LogSender is the dev mailbox: the mail is written to the worker log instead of being sent (D7-01, dev).
type LogSender struct{ Log *slog.Logger }

func (s LogSender) Send(_ context.Context, to, subject, body string) error {
	s.Log.Info("dev mailbox", "to", to, "subject", subject, "body", body)
	return nil
}

// SMTPSender sends through SMTP_HOST: port 465 uses implicit TLS, other ports STARTTLS when the server offers it.
type SMTPSender struct {
	Host, Port, User, Pass, From string
}

func (s SMTPSender) message(to, subject, body string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\n", s.From, to, mime.QEncoding.Encode("utf-8", subject), time.Now().UTC().Format(time.RFC1123Z))
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return []byte(b.String())
}

func (s SMTPSender) Send(ctx context.Context, to, subject, body string) error {
	addr := net.JoinHostPort(s.Host, s.Port)
	var auth smtp.Auth
	if s.User != "" {
		auth = smtp.PlainAuth("", s.User, s.Pass, s.Host)
	}
	from := s.From
	if a, err := mailAddress(s.From); err == nil {
		from = a
	}
	if s.Port != "465" {
		return smtp.SendMail(addr, auth, from, []string{to}, s.message(to, subject, body))
	}
	d := &tls.Dialer{Config: &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(s.message(to, subject, body)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func mailAddress(s string) (string, error) {
	if i, j := strings.LastIndex(s, "<"), strings.LastIndex(s, ">"); i >= 0 && j > i {
		return s[i+1 : j], nil
	}
	return "", fmt.Errorf("no address")
}

const maxAttempts = 5

// Outbox sends queued mail. One row at a time under SKIP LOCKED, so several workers never send twice.
type Outbox struct {
	DB     *pgxpool.Pool
	Sender Sender
	Log    *slog.Logger
}

// SendNext sends at most one mail; false when nothing is due.
func (o Outbox) SendNext(ctx context.Context) (bool, error) {
	tx, err := o.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var id int64
	var to, tpl string
	var raw []byte
	var attempts int
	err = tx.QueryRow(ctx, `SELECT id, to_email, template, payload, attempts FROM mail_outbox WHERE status = 'queued' AND next_attempt_at <= NOW()
		ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &to, &tpl, &raw, &attempts)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	fields := map[string]string{}
	_ = json.Unmarshal(raw, &fields)
	subject, body, rerr := Render(tpl, fields)
	sendErr := rerr
	if sendErr == nil {
		sendErr = o.Sender.Send(ctx, to, subject, body)
	}
	if sendErr == nil {
		_, err = tx.Exec(ctx, `UPDATE mail_outbox SET status = 'sent', sent_at = NOW(), attempts = attempts + 1, payload = '{}'::jsonb, last_error = NULL WHERE id = $1`, id)
	} else {
		attempts++
		status := "queued"
		if attempts >= maxAttempts || rerr != nil {
			status = "failed"
		}
		o.Log.Warn("mail not sent", "id", id, "template", tpl, "attempt", attempts, "error", sendErr)
		_, err = tx.Exec(ctx, `UPDATE mail_outbox SET status = $2, attempts = $3, last_error = $4, next_attempt_at = NOW() + make_interval(secs => $5),
			payload = CASE WHEN $2 = 'failed' THEN '{}'::jsonb ELSE payload END WHERE id = $1`, id, status, attempts, sendErr.Error(), float64(30*attempts*attempts))
	}
	if err != nil {
		return true, err
	}
	return true, tx.Commit(ctx)
}

// Drain sends everything that is due.
func (o Outbox) Drain(ctx context.Context) (int, error) {
	n := 0
	for {
		ok, err := o.SendNext(ctx)
		if err != nil || !ok {
			return n, err
		}
		n++
	}
}
