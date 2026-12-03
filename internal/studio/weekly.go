package studio

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sophat95/Video-editing-backend/internal/skills"
)

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

var vnTZ = time.FixedZone("ICT", 7*3600)

// Weekly is the Gate S5 report (QT-08 steps 33-35, Q-06 default: weekly): new orders and revenue of the last 7 days,
// and everything that needs the CEO now, whatever its age: orders "Cần xử lý" (E4), bank transfers "Chờ đối soát
// tay" (E3), money to refund (E5 overpaid, E7 paid twice). Reply drafts only; nothing is sent or refunded (E17).
func Weekly(ctx context.Context, q querier, now time.Time, note string) (skills.Report, error) {
	from := now.Add(-7 * 24 * time.Hour)
	rep := skills.Report{Question: "Sếp duyệt các câu trả lời và xử lý đơn lỗi như đề xuất chưa ạ? Sếp tự gửi trả lời và tự hoàn tiền; hệ thống không gửi gì.", ApproveLabel: "Đã xem, sếp tự xử lý"}
	var newOrders, paid int
	var revenue int64
	if err := q.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'paid'), COALESCE(sum(amount_vnd) FILTER (WHERE status = 'paid'), 0)
		FROM orders WHERE created_at >= $1`, from).Scan(&newOrders, &paid, &revenue); err != nil {
		return rep, err
	}
	sec := []skills.Section{}
	if note != "" {
		sec = append(sec, skills.Section{Type: "notice", Title: "Tổng hợp lại theo yêu cầu", Text: note})
	}
	sec = append(sec, skills.Section{Type: "kv", Title: fmt.Sprintf("Tuần %s – %s", from.In(vnTZ).Format("02/01"), now.In(vnTZ).Format("02/01")), Rows: [][]string{
		{"Đơn mới", fmt.Sprint(newOrders)}, {"Đã thanh toán", fmt.Sprint(paid)}, {"Doanh thu", vnd(int(revenue))}}})

	type row struct {
		code, email, product string
		amount, received     int64
		note                 *string
	}
	collect := func(sql string, args ...any) ([]row, error) {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.code, &r.email, &r.product, &r.amount, &r.received, &r.note); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	review, err := collect(`SELECT o.code, c.email, p.name, o.amount_vnd, o.received_vnd, o.note FROM orders o JOIN customers c ON c.id = o.customer_id
		JOIN products p ON p.id = o.product_id WHERE o.status = 'review' ORDER BY o.created_at`)
	if err != nil {
		return rep, err
	}
	refunds, err := collect(`SELECT o.code, c.email, p.name, o.refund_due_vnd, o.received_vnd, o.note FROM orders o JOIN customers c ON c.id = o.customer_id
		JOIN products p ON p.id = o.product_id WHERE o.refund_due_vnd > 0 AND o.status <> 'refunded' ORDER BY o.created_at`)
	if err != nil {
		return rep, err
	}
	rows := [][]string{}
	drafts := map[string]string{}
	for _, r := range review {
		rows = append(rows, []string{r.code, r.email, r.product, vnd(int(r.amount)), vnd(int(r.received))})
		drafts["review_"+r.code] = fmt.Sprintf("Chào bạn,\n\nĐơn %s (%s) của bạn mới nhận %s trên tổng %s. Bạn vui lòng chuyển thêm %s với nội dung %s, hoặc trả lời email này để mình hỗ trợ.\n\nCảm ơn bạn,\n[tên]",
			r.code, r.product, vnd(int(r.received)), vnd(int(r.amount)), vnd(int(r.amount-r.received)), r.code)
	}
	sec = append(sec, skills.Section{Type: "table", Title: fmt.Sprintf("Đơn Cần xử lý (E4): %d", len(review)), Cols: []string{"Đơn", "Khách", "Sản phẩm", "Giá", "Đã nhận"}, Rows: rows})

	trows, err := q.Query(ctx, `SELECT sepay_id::text, amount_vnd, COALESCE(content, ''), transaction_at FROM bank_transactions WHERE status = 'unmatched' ORDER BY transaction_at`)
	if err != nil {
		return rep, err
	}
	rows = [][]string{}
	for trows.Next() {
		var id, content string
		var amount int64
		var at time.Time
		if err := trows.Scan(&id, &amount, &content, &at); err != nil {
			trows.Close()
			return rep, err
		}
		rows = append(rows, []string{id, vnd(int(amount)), content, at.In(vnTZ).Format("15:04 02/01")})
	}
	trows.Close()
	sec = append(sec, skills.Section{Type: "table", Title: fmt.Sprintf("Chờ đối soát tay (E3): %d", len(rows)), Cols: []string{"Mã giao dịch", "Số tiền", "Nội dung", "Lúc"}, Rows: rows})

	rows = [][]string{}
	for _, r := range refunds {
		rows = append(rows, []string{r.code, r.email, r.product, vnd(int(r.amount))})
		drafts["refund_"+r.code] = fmt.Sprintf("Chào bạn,\n\nĐơn %s (%s) bên mình nhận thừa %s. Bạn gửi giúp số tài khoản nhận lại tiền, mình sẽ chuyển trả trong thời gian sớm nhất.\n\nCảm ơn bạn,\n[tên]",
			r.code, r.product, vnd(int(r.amount)))
	}
	sec = append(sec, skills.Section{Type: "table", Title: fmt.Sprintf("Cần hoàn tiền (E5, E7): %d", len(refunds)), Cols: []string{"Đơn", "Khách", "Sản phẩm", "Cần hoàn"}, Rows: rows})
	sec = append(sec, skills.Section{Type: "text", Title: "Yêu cầu hỗ trợ", Text: "Website chưa có kênh nhận yêu cầu hỗ trợ (QT-08 Q-08 chưa chốt): yêu cầu qua email sếp tự đọc."})
	for _, r := range review {
		sec = append(sec, skills.Section{Type: "draft", Key: "review_" + r.code, Title: "Nháp trả lời đơn " + r.code + " (sếp tự gửi)", Text: drafts["review_"+r.code]})
	}
	for _, r := range refunds {
		sec = append(sec, skills.Section{Type: "draft", Key: "refund_" + r.code, Title: "Nháp trả lời hoàn tiền " + r.code + " (sếp tự chuyển tiền và gửi)", Text: drafts["refund_"+r.code]})
	}
	sec = append(sec, skills.Section{Type: "notice", Title: "Không gửi gì tự động (E17)", Text: "Duyệt chỉ ghi nhận sếp đã xem. Xác nhận đơn, đánh dấu đã hoàn tiền làm ở màn Cửa hàng."})
	rep.Sections = sec
	rep.Data, _ = json.Marshal(map[string]any{"drafts": drafts, "review": len(review), "refunds": len(refunds)})
	return rep, nil
}
