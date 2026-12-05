package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/mail"
)

// Actor is who changed an order: the system (webhook, reconcile, expiry) or the CEO (user + IP), for order_events.
type Actor struct {
	UserID *uuid.UUID
	IP     string
}

var System = Actor{}

func (a Actor) kind() string {
	if a.UserID != nil {
		return "ceo"
	}
	return "system"
}

// logEvent appends to order_events (append-only, D9-06).
func logEvent(ctx context.Context, tx pgx.Tx, orderID *string, txnID *int64, a Actor, action, note string) error {
	var ip *string
	if a.IP != "" {
		ip = &a.IP
	}
	_, err := tx.Exec(ctx, `INSERT INTO order_events (order_id, txn_id, actor, user_id, ip, action, note) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7)`,
		orderID, txnID, a.kind(), a.UserID, ip, action, note)
	return err
}

type Service struct {
	DB      *pgxpool.Pool
	Bank    Bank
	TTL     time.Duration // ORDER_TTL_HOURS (GD-04: 24 h)
	ShopURL string
	// Files signs download links; DownloadTTL = DOWNLOAD_LINK_TTL (GD-05: 24 h).
	Files       DownloadStore
	DownloadTTL time.Duration
}

const orderCols = `o.id::text, o.code, p.slug, p.name, o.amount_vnd, o.received_vnd, o.refund_due_vnd, o.status, o.expires_at, o.paid_at, o.created_at, c.email, o.note`
const orderFrom = ` FROM orders o JOIN products p ON p.id = o.product_id JOIN customers c ON c.id = o.customer_id`

func scanOrder(row pgx.Row) (*Order, error) {
	o := &Order{}
	err := row.Scan(&o.ID, &o.Code, &o.ProductSlug, &o.ProductName, &o.AmountVND, &o.ReceivedVND, &o.RefundDueVND, &o.Status, &o.ExpiresAt, &o.PaidAt,
		&o.CreatedAt, &o.CustomerEmail, &o.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	o.StatusLabel = StatusLabels[o.Status]
	return o, nil
}

func (s *Service) Payment(o *Order) Payment {
	return Payment{BankCode: s.Bank.Code, AccountNo: s.Bank.AccountNo, AccountName: s.Bank.AccountName, AmountVND: o.AmountVND, Content: o.Code,
		QRURL: s.Bank.QRURL(o.AmountVND, o.Code), Ready: s.Bank.Ready()}
}

// Create opens an order for a product on sale (step 22). An owned product is refused (E6); a still-open order for
// the same product is returned again instead of creating a second transfer code.
func (s *Service) Create(ctx context.Context, customerID uuid.UUID, slug string) (*Order, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var productID uuid.UUID
	var price int64
	if err := tx.QueryRow(ctx, `SELECT id, price_vnd FROM products WHERE slug = $1 AND status = 'active'`, slug).Scan(&productID, &price); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrProductNotFound
		}
		return nil, err
	}
	// Serialize buys of one customer so two clicks never create two codes.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM customers WHERE id = $1 FOR UPDATE`, customerID); err != nil {
		return nil, err
	}
	var owned bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM entitlements WHERE customer_id = $1 AND product_id = $2 AND revoked_at IS NULL)`, customerID, productID).Scan(&owned); err != nil {
		return nil, err
	}
	if owned {
		return nil, ErrOwned
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM orders WHERE customer_id = $1 AND product_id = $2 AND status = 'pending' AND expires_at > NOW() AND amount_vnd = $3
		ORDER BY created_at DESC LIMIT 1`, customerID, productID, price).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO orders (customer_id, product_id, amount_vnd, expires_at) VALUES ($1, $2, $3, NOW() + make_interval(secs => $4)) RETURNING id::text`,
			customerID, productID, price, s.TTL.Seconds()).Scan(&id)
		if err == nil {
			err = logEvent(ctx, tx, &id, nil, System, "created", "Khách tạo đơn trên website")
		}
	}
	if err != nil {
		return nil, err
	}
	o, err := scanOrder(tx.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.id = $1`, id))
	if err != nil {
		return nil, err
	}
	return o, tx.Commit(ctx)
}

// ForCustomer returns one of the customer's orders by code; another customer's code is "not found".
func (s *Service) ForCustomer(ctx context.Context, customerID uuid.UUID, code string) (*Order, error) {
	o, err := scanOrder(s.DB.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.code = $1 AND o.customer_id = $2`, strings.ToUpper(code), customerID))
	if o != nil {
		o.CustomerEmail = ""
	}
	return o, err
}

// ExpireDue moves unpaid orders past their 24 h to Hết hạn (E8). A late exact payment still opens them (E9).
func (s *Service) ExpireDue(ctx context.Context) (int64, error) {
	tag, err := s.DB.Exec(ctx, `WITH e AS (UPDATE orders SET status = 'expired', updated_at = NOW() WHERE status = 'pending' AND expires_at <= NOW() RETURNING id)
		INSERT INTO order_events (order_id, actor, action, note) SELECT id, 'system', 'expired', 'Quá hạn giữ đơn, chưa nhận tiền' FROM e`)
	return tag.RowsAffected(), err
}

// Txn is one incoming bank transaction, from the webhook or from the reconcile API.
type Txn struct {
	SepayID       int64
	Gateway       string
	AccountNumber string
	Type          string // "in" or "out"
	Amount        int64
	Code, Content string
	At            *time.Time
	Raw           json.RawMessage
}

// Outcomes of Process (also written to webhook_log).
const (
	OutPaid      = "paid"
	OutOverpaid  = "paid_overpaid"
	OutUnderpaid = "underpaid"
	OutUnmatched = "unmatched"
	OutRefundDue = "refund_due"
	OutDuplicate = "duplicate"
	OutIgnored   = "ignored"
)

// Process records a transaction once (unique sepay_id) and applies it to its order inside one transaction.
func (s *Service) Process(ctx context.Context, t Txn, source string) (string, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	raw := t.Raw
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	status := "unmatched"
	if t.Type != "in" || t.Amount <= 0 || (s.Bank.AccountNo != "" && t.AccountNumber != "" && t.AccountNumber != s.Bank.AccountNo) {
		status = "ignored"
	}
	var txnID int64
	err = tx.QueryRow(ctx, `INSERT INTO bank_transactions (sepay_id, source, gateway, account_number, amount_vnd, content, transaction_at, status, raw)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (sepay_id) DO NOTHING RETURNING id`,
		t.SepayID, source, t.Gateway, t.AccountNumber, t.Amount, strings.TrimSpace(t.Content), t.At, status, raw).Scan(&txnID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutDuplicate, nil // already processed (BR-05, D8-03)
	}
	if err != nil {
		return "", err
	}
	if status == "ignored" {
		return OutIgnored, tx.Commit(ctx)
	}
	code := ExtractCode(t.Code, t.Content)
	unmatched := func(why string) (string, error) { // E3: Chờ đối soát tay
		if err := logEvent(ctx, tx, nil, &txnID, System, "payment_unmatched", why); err != nil {
			return "", err
		}
		return OutUnmatched, tx.Commit(ctx)
	}
	if code == "" {
		return unmatched("Nội dung chuyển khoản không có mã đơn (" + source + ")")
	}
	o, err := scanOrder(tx.QueryRow(ctx, `SELECT `+orderCols+orderFrom+` WHERE o.code = $1 FOR UPDATE OF o`, code))
	if errors.Is(err, ErrNotFound) {
		return unmatched("Mã " + code + " không có đơn nào (" + source + ")")
	}
	if err != nil {
		return "", err
	}
	out, err := s.apply(ctx, tx, txnID, o, t.Amount, System, source)
	if err != nil {
		return "", err
	}
	return out, tx.Commit(ctx)
}

// apply is QT-08 §6 for a transaction that names an order.
func (s *Service) apply(ctx context.Context, tx pgx.Tx, txnID int64, o *Order, amount int64, a Actor, via string) (string, error) {
	link := func(st string) error {
		if _, err := tx.Exec(ctx, `UPDATE bank_transactions SET order_id = $2, status = $3 WHERE id = $1`, txnID, o.ID, st); err != nil {
			return err
		}
		return logEvent(ctx, tx, &o.ID, &txnID, a, "payment_"+st, fmt.Sprintf("Nhận %sđ qua %s", VND(amount), via))
	}
	switch o.Status {
	case "pending", "expired": // E9: a late payment of the right amount still opens the order
		if amount >= o.AmountVND {
			if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'paid', received_vnd = $2, refund_due_vnd = $3, paid_at = NOW(), updated_at = NOW() WHERE id = $1`,
				o.ID, amount, amount-o.AmountVND); err != nil {
				return "", err
			}
			if err := link("matched"); err != nil {
				return "", err
			}
			if err := s.grant(ctx, tx, o); err != nil {
				return "", err
			}
			if amount > o.AmountVND {
				return OutOverpaid, nil // E5: open, refund the extra by hand
			}
			return OutPaid, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'review', received_vnd = received_vnd + $2, updated_at = NOW() WHERE id = $1`, o.ID, amount); err != nil {
			return "", err
		}
		return OutUnderpaid, link("underpaid") // E4: no access, Cần xử lý
	case "review":
		if _, err := tx.Exec(ctx, `UPDATE orders SET received_vnd = received_vnd + $2, updated_at = NOW() WHERE id = $1`, o.ID, amount); err != nil {
			return "", err
		}
		return OutUnderpaid, link("underpaid") // the CEO confirms by hand once the total is right
	default: // paid or refunded: a second payment for the same order (E7)
		if _, err := tx.Exec(ctx, `UPDATE orders SET refund_due_vnd = refund_due_vnd + $2, updated_at = NOW() WHERE id = $1`, o.ID, amount); err != nil {
			return "", err
		}
		return OutRefundDue, link("refund_due")
	}
}

var nameKeep = regexp.MustCompile(`[^\p{L}\p{M}\p{N} .,:()+&'/!?-]+`)

// grant gives access (step 25) and queues the confirmation email (step 26). A re-purchase after a refund re-activates.
// Files: the current version is recorded (free updates inside its major, GD-06). Courses: a student code (BR-08).
func (s *Service) grant(ctx context.Context, tx pgx.Tx, o *Order) error {
	var typ, groupLink string
	var semver *string
	if err := tx.QueryRow(ctx, `SELECT p.type, p.group_link, (SELECT v.semver FROM product_versions v WHERE v.product_id = p.id AND v.status = 'ready'
		ORDER BY string_to_array(v.semver, '.')::int[] DESC LIMIT 1) FROM products p WHERE p.slug = $1`, o.ProductSlug).Scan(&typ, &groupLink, &semver); err != nil {
		return err
	}
	var major *int
	if typ == "course" {
		semver = nil
	} else if semver != nil {
		if m, err := strconv.Atoi(strings.SplitN(*semver, ".", 2)[0]); err == nil {
			major = &m
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO entitlements (customer_id, product_id, order_id, major_version, purchased_version)
		SELECT customer_id, product_id, id, $2, $3 FROM orders WHERE id = $1
		ON CONFLICT (customer_id, product_id) DO UPDATE SET order_id = EXCLUDED.order_id, major_version = EXCLUDED.major_version,
		purchased_version = EXCLUDED.purchased_version, revoked_at = NULL, granted_at = NOW()`, o.ID, major, semver); err != nil {
		return err
	}
	name := strings.Join(strings.Fields(nameKeep.ReplaceAllString(o.ProductName, " ")), " ")
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	if name == "" {
		name = "sản phẩm"
	}
	library := strings.TrimRight(s.ShopURL, "/") + "/?screen=library"
	fields := map[string]string{"code": o.Code, "amount": VND(o.AmountVND), "product": name, "link": library}
	if typ != "course" {
		return mail.Enqueue(ctx, tx, o.CustomerEmail, "order_paid", fields)
	}
	var student string
	if err := tx.QueryRow(ctx, `INSERT INTO student_codes (order_id, customer_id, product_id) SELECT id, customer_id, product_id FROM orders WHERE id = $1
		ON CONFLICT (order_id) DO UPDATE SET order_id = EXCLUDED.order_id RETURNING code`, o.ID).Scan(&student); err != nil {
		return err
	}
	if err := logEvent(ctx, tx, &o.ID, nil, System, "student_code", "Cấp mã học viên "+student); err != nil {
		return err
	}
	fields["student"] = student
	fields["group"] = library // no group link yet: the library page shows it once the CEO adds one
	if mail.GroupLinkOK(groupLink) {
		fields["group"] = groupLink
	}
	return mail.Enqueue(ctx, tx, o.CustomerEmail, "order_paid_course", fields)
}
