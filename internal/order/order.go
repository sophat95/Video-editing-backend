// Package order is buying a product (QT-08 §4 D): an order with its own transfer code (CAOxxxx) and a VietQR,
// SePay bank notifications (webhook + periodic reconcile), and the CEO's manual follow-up. Access is granted only
// when a transfer with the order code and at least the full amount arrives (BR-04); each bank transaction is
// processed once (BR-05). Nothing here refunds money: the CEO does that and marks it (BR-03).
package order

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sophat95/Video-editing-backend/internal/platform/httpx"
)

var (
	ErrProductNotFound = httpx.New(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Sản phẩm không có hoặc đã ngừng bán.")
	ErrOwned           = httpx.New(http.StatusConflict, "ALREADY_OWNED", "Bạn đã sở hữu sản phẩm này. Tải lại trong \"Sản phẩm của tôi\".")
	ErrNotFound        = httpx.New(http.StatusNotFound, "ORDER_NOT_FOUND", "Không tìm thấy đơn.")
	ErrTxnNotFound     = httpx.New(http.StatusNotFound, "TRANSACTION_NOT_FOUND", "Không tìm thấy giao dịch.")
	ErrState           = httpx.New(http.StatusConflict, "ORDER_STATE", "Trạng thái đơn không cho phép thao tác này.")
	ErrTxnHandled      = httpx.New(http.StatusConflict, "TRANSACTION_HANDLED", "Giao dịch này đã được xử lý.")
	ErrBadInput        = httpx.New(http.StatusBadRequest, "INVALID_INPUT", "Dữ liệu không hợp lệ.")
	ErrSignature       = httpx.New(http.StatusUnauthorized, "INVALID_SIGNATURE", "Chữ ký không hợp lệ.")
)

var StatusLabels = map[string]string{"pending": "Chờ thanh toán", "paid": "Đã thanh toán", "expired": "Hết hạn", "review": "Cần xử lý", "refunded": "Đã hoàn tiền"}

// codeRe finds the order code inside a bank transfer description; banks often add text around it or drop spaces.
var codeRe = regexp.MustCompile(`(?i)CAO\s?([0-9]{4,10})`)

func ExtractCode(texts ...string) string {
	for _, t := range texts {
		if m := codeRe.FindStringSubmatch(t); m != nil {
			return "CAO" + m[1]
		}
	}
	return ""
}

// Bank is where buyers transfer (SEPAY_BANK_CODE, SEPAY_ACCOUNT_NO, SEPAY_ACCOUNT_NAME).
type Bank struct{ Code, AccountNo, AccountName string }

func (b Bank) Ready() bool { return b.Code != "" && b.AccountNo != "" && b.AccountName != "" }

// QRURL is the VietQR image for the exact amount and transfer content (img.vietqr.io, as in the SePay playbook).
func (b Bank) QRURL(amount int64, content string) string {
	if !b.Ready() {
		return ""
	}
	q := url.Values{"amount": {fmt.Sprint(amount)}, "addInfo": {content}, "accountName": {b.AccountName}}
	return fmt.Sprintf("https://img.vietqr.io/image/%s-%s-compact2.png?%s", url.PathEscape(b.Code), url.PathEscape(b.AccountNo), q.Encode())
}

// VND formats 390000 as "390.000" (mail template field).
func VND(n int64) string {
	s := fmt.Sprint(n)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	return b.String()
}

type Order struct {
	ID            string     `json:"id"`
	Code          string     `json:"code"`
	ProductSlug   string     `json:"product_slug"`
	ProductName   string     `json:"product_name"`
	AmountVND     int64      `json:"amount_vnd"`
	ReceivedVND   int64      `json:"received_vnd"`
	RefundDueVND  int64      `json:"refund_due_vnd"`
	Status        string     `json:"status"`
	StatusLabel   string     `json:"status_label"`
	ExpiresAt     time.Time  `json:"expires_at"`
	PaidAt        *time.Time `json:"paid_at"`
	CreatedAt     time.Time  `json:"created_at"`
	CustomerEmail string     `json:"customer_email,omitempty"` // admin views only
	Note          string     `json:"note,omitempty"`
}

// Payment is what the checkout page shows: transfer exactly this amount with exactly this content.
type Payment struct {
	BankCode    string `json:"bank_code"`
	AccountNo   string `json:"account_no"`
	AccountName string `json:"account_name"`
	AmountVND   int64  `json:"amount_vnd"`
	Content     string `json:"content"`
	QRURL       string `json:"qr_url"`
	Ready       bool   `json:"ready"`
}
