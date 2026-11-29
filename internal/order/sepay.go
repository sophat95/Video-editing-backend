package order

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Webhook signature as documented in .claude/references/sepay-integration-playbook.md: header X-Sepay-Signature =
// "sha256=" + hex(HMAC-SHA256(secret, X-Sepay-Timestamp + "." + raw body)), with the full secret including "whsec_".
// ⚠️ Not yet checked against a live SePay account (no keys in dev).
const SignatureMaxAge = 15 * time.Minute

func Sign(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp + "." + string(body)))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// VerifySignature fails closed: no secret configured, a bad signature or a stale timestamp are all refused.
func VerifySignature(secret, signature, timestamp string, body []byte, now time.Time) bool {
	if secret == "" || signature == "" || timestamp == "" {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); math.Abs(d.Seconds()) > SignatureMaxAge.Seconds() {
		return false
	}
	return hmac.Equal([]byte(signature), []byte(Sign(secret, timestamp, body)))
}

// webhookBody is SePay's transaction notification.
type webhookBody struct {
	ID              int64   `json:"id"`
	Gateway         string  `json:"gateway"`
	TransactionDate string  `json:"transactionDate"`
	AccountNumber   string  `json:"accountNumber"`
	Code            *string `json:"code"`
	Content         string  `json:"content"`
	TransferType    string  `json:"transferType"`
	TransferAmount  int64   `json:"transferAmount"`
	ReferenceCode   string  `json:"referenceCode"`
	Description     string  `json:"description"`
}

var vnZone = time.FixedZone("ICT", 7*3600)

func parseTime(s string) *time.Time {
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, vnZone); err == nil {
		return &t
	}
	return nil
}

// ParseWebhook turns a verified body into a Txn.
func ParseWebhook(body []byte) (Txn, error) {
	var w webhookBody
	if err := json.Unmarshal(body, &w); err != nil || w.ID <= 0 {
		return Txn{}, fmt.Errorf("bad sepay body: %v", err)
	}
	code := ""
	if w.Code != nil {
		code = *w.Code
	}
	return Txn{SepayID: w.ID, Gateway: w.Gateway, AccountNumber: w.AccountNumber, Type: w.TransferType, Amount: w.TransferAmount,
		Code: code, Content: w.Content + " " + w.Description, At: parseTime(w.TransactionDate), Raw: body}, nil
}

func (s *Service) LogWebhook(ctx context.Context, ip string, ok bool, outcome string, sepayID *int64, body []byte) {
	sum := sha256.Sum256(body)
	_, _ = s.DB.Exec(ctx, `INSERT INTO webhook_log (ip, signature_ok, outcome, sepay_id, body_sha256) VALUES ($1,$2,$3,$4,$5)`, ip, ok, outcome, sepayID, hex.EncodeToString(sum[:]))
}

// Source lists recent incoming transactions for the reconcile job (GD-07, E12).
type Source interface {
	Recent(ctx context.Context) ([]Txn, error)
}

// SepayAPI reads GET {SEPAY_API_URL}/userapi/transactions/list with "Authorization: Bearer SEPAY_API_KEY".
// ⚠️ Field names follow SePay's public user API docs; not yet checked against a live account (no keys in dev).
type SepayAPI struct {
	BaseURL, Key, AccountNo string
	HTTP                    *http.Client
}

type apiTxn struct {
	ID                 json.Number `json:"id"`
	BankBrandName      string      `json:"bank_brand_name"`
	AccountNumber      string      `json:"account_number"`
	TransactionDate    string      `json:"transaction_date"`
	AmountIn           json.Number `json:"amount_in"`
	TransactionContent string      `json:"transaction_content"`
	Code               *string     `json:"code"`
}

func (a SepayAPI) Recent(ctx context.Context) ([]Txn, error) {
	q := url.Values{"limit": {"100"}}
	if a.AccountNo != "" {
		q.Set("account_number", a.AccountNo)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(a.BaseURL, "/")+"/userapi/transactions/list?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set("Accept", "application/json")
	c := a.HTTP
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sepay api: HTTP %d", res.StatusCode)
	}
	var out struct {
		Transactions []apiTxn `json:"transactions"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("sepay api: %w", err)
	}
	txns := make([]Txn, 0, len(out.Transactions))
	for _, t := range out.Transactions {
		id, err1 := t.ID.Int64()
		amt, err2 := t.AmountIn.Float64()
		if err1 != nil || err2 != nil || amt <= 0 {
			continue // outgoing or unreadable
		}
		code := ""
		if t.Code != nil {
			code = *t.Code
		}
		raw, _ := json.Marshal(t)
		txns = append(txns, Txn{SepayID: id, Gateway: t.BankBrandName, AccountNumber: t.AccountNumber, Type: "in", Amount: int64(math.Round(amt)),
			Code: code, Content: t.TransactionContent, At: parseTime(t.TransactionDate), Raw: raw})
	}
	return txns, nil
}

// Reconcile processes every recent transaction; ones already seen are skipped by the unique sepay_id (D8-05).
type Reconciler struct {
	Svc    *Service
	Source Source
	Log    *slog.Logger
}

func (r Reconciler) Run(ctx context.Context) (map[string]int, error) {
	txns, err := r.Source.Recent(ctx)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, t := range txns {
		out, err := r.Svc.Process(ctx, t, "reconcile")
		if err != nil {
			return count, err
		}
		count[out]++
	}
	if r.Log != nil {
		r.Log.Info("payment reconcile", "seen", len(txns), "outcomes", count)
	}
	return count, nil
}
