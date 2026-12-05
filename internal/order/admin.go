package order

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// List is the admin order list. status "action" = what needs the CEO (Cần xử lý, or paid with money to give back).
func (s *Service) List(ctx context.Context, status string) ([]Order, error) {
	where, args := "", []any{}
	switch status {
	case "", "all":
	case "action":
		where = ` WHERE o.status = 'review' OR (o.status = 'paid' AND o.refund_due_vnd > 0)`
	case "pending", "paid", "expired", "review", "refunded":
		where, args = ` WHERE o.status = $1`, []any{status}
	default:
		return nil, ErrBadInput
	}
	rows, err := s.DB.Query(ctx, `SELECT `+orderCols+orderFrom+where+` ORDER BY o.created_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

type Transaction struct {
	ID            int64      `json:"id"`
	SepayID       int64      `json:"sepay_id"`
	Source        string     `json:"source"`
	Gateway       string     `json:"gateway"`
	AmountVND     int64      `json:"amount_vnd"`
	Content       string     `json:"content"`
	TransactionAt *time.Time `json:"transaction_at"`
	OrderCode     *string    `json:"order_code"`
	Status        string     `json:"status"`
	ResolvedNote  *string    `json:"resolved_note"`
	ResolvedAt    *time.Time `json:"resolved_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Transactions lists bank transactions; "action" = Chờ đối soát tay (E3) and Cần hoàn tiền (E7), still open.
func (s *Service) Transactions(ctx context.Context, status string) ([]Transaction, error) {
	where, args := "", []any{}
	switch status {
	case "", "all":
	case "action":
		where = ` WHERE t.status IN ('unmatched', 'refund_due')`
	case "matched", "underpaid", "unmatched", "refund_due", "ignored", "resolved":
		where, args = ` WHERE t.status = $1`, []any{status}
	default:
		return nil, ErrBadInput
	}
	rows, err := s.DB.Query(ctx, `SELECT t.id, t.sepay_id, t.source, t.gateway, t.amount_vnd, t.content, t.transaction_at, o.code, t.status, t.resolved_note,
		t.resolved_at, t.created_at FROM bank_transactions t LEFT JOIN orders o ON o.id = t.order_id`+where+` ORDER BY t.created_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Transaction])
}

func note(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || len([]rune(n)) > 500 || strings.ContainsRune(n, 0) {
		return "", ErrBadInput
	}
	return n, nil
}

func (s *Service) lockOrder(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*Order, error) {
	return scanOrder(tx.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.id = $1 FOR UPDATE OF o`, id))
}

// Confirm is the CEO opening a Cần xử lý order by hand (§7: Cần xử lý → Đã thanh toán), e.g. after the buyer paid the rest.
func (s *Service) Confirm(ctx context.Context, id uuid.UUID, a Actor, rawNote string) (*Order, error) {
	n, err := note(rawNote)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.lockOrder(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if o.Status != "review" {
		return nil, ErrState
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'paid', paid_at = NOW(), note = $2, updated_at = NOW() WHERE id = $1`, id, "CEO xác nhận tay: "+n); err != nil {
		return nil, err
	}
	if err := logEvent(ctx, tx, &o.ID, nil, a, "ceo_confirm", n); err != nil {
		return nil, err
	}
	if err := s.grant(ctx, tx, o); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return scanOrder(s.DB.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.id = $1`, id))
}

// MarkRefunded records that the CEO sent the money back (§7: Đã thanh toán → Đã hoàn tiền). Access is withdrawn.
func (s *Service) MarkRefunded(ctx context.Context, id uuid.UUID, a Actor, rawNote string) (*Order, error) {
	n, err := note(rawNote)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	o, err := s.lockOrder(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if o.Status != "paid" && o.Status != "review" {
		return nil, ErrState
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'refunded', refund_due_vnd = 0, note = $2, updated_at = NOW() WHERE id = $1`, id, "CEO đã hoàn tiền: "+n); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE entitlements SET revoked_at = NOW() WHERE order_id = $1 AND revoked_at IS NULL`, id); err != nil {
		return nil, err
	}
	if err := logEvent(ctx, tx, &o.ID, nil, a, "ceo_refunded", n); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return scanOrder(s.DB.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.id = $1`, id))
}

// ResolveTxn closes a transaction that needs the CEO. With an order code, a Chờ đối soát tay transfer is applied to
// that order (same rules as a matched transfer); without one it is only marked handled (refunded, contacted, ...).
func (s *Service) ResolveTxn(ctx context.Context, id int64, a Actor, orderCode, rawNote string) (*Transaction, error) {
	n, err := note(rawNote)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var status string
	var amount int64
	var orderID *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT status, amount_vnd, order_id FROM bank_transactions WHERE id = $1 FOR UPDATE`, id).Scan(&status, &amount, &orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTxnNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != "unmatched" && status != "refund_due" {
		return nil, ErrTxnHandled
	}
	code := ExtractCode(orderCode)
	switch {
	case code != "" && status == "unmatched":
		o, err := scanOrder(tx.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.code = $1 FOR UPDATE OF o`, code))
		if err != nil {
			return nil, err
		}
		if _, err := s.apply(ctx, tx, id, o, amount, a, "CEO gán tay"); err != nil {
			return nil, err
		}
		if err := logEvent(ctx, tx, &o.ID, &id, a, "ceo_assign", n); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE bank_transactions SET resolved_note = $2, resolved_at = NOW() WHERE id = $1`, id, "Gán tay vào "+code+": "+n); err != nil {
			return nil, err
		}
	case strings.TrimSpace(orderCode) != "":
		return nil, ErrBadInput
	default:
		if status == "refund_due" && orderID != nil {
			if _, err := tx.Exec(ctx, `UPDATE orders SET refund_due_vnd = GREATEST(refund_due_vnd - $2, 0), updated_at = NOW() WHERE id = $1`, *orderID, amount); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE bank_transactions SET status = 'resolved', resolved_note = $2, resolved_at = NOW() WHERE id = $1`, id, n); err != nil {
			return nil, err
		}
		var oid *string
		if orderID != nil {
			v := orderID.String()
			oid = &v
		}
		if err := logEvent(ctx, tx, oid, &id, a, "ceo_resolve", n); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT t.id, t.sepay_id, t.source, t.gateway, t.amount_vnd, t.content, t.transaction_at, o.code, t.status, t.resolved_note,
		t.resolved_at, t.created_at FROM bank_transactions t LEFT JOIN orders o ON o.id = t.order_id WHERE t.id = $1`, id)
	if err != nil {
		return nil, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Transaction])
	return &t, err
}

type Event struct {
	ID        int64     `json:"id"`
	TxnID     *int64    `json:"txn_id"`
	Actor     string    `json:"actor"`
	UserEmail *string   `json:"user_email"`
	IP        *string   `json:"ip"`
	Action    string    `json:"action"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

// Events is the order's append-only history (D9-06).
func (s *Service) Events(ctx context.Context, id uuid.UUID) ([]Event, error) {
	rows, err := s.DB.Query(ctx, `SELECT e.id, e.txn_id, e.actor, u.email, e.ip, e.action, e.note, e.created_at FROM order_events e
		LEFT JOIN users u ON u.id = e.user_id WHERE e.order_id = $1 ORDER BY e.created_at, e.id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}
