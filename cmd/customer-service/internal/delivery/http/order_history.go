package httpdelivery

import (
	"html/template"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type orderSummary struct {
	ID                string  `json:"id"`
	Plan              string  `json:"plan"`
	AmountVND         int64   `json:"amount_vnd"`
	Status            string  `json:"status"`
	CreatedAt         string  `json:"created_at"`
	PaidAt            *string `json:"paid_at"`
	CreditGrantMS     int64   `json:"credit_grant_ms"`
	CreditGrantStatus string  `json:"credit_grant_status"`
	LiveMinutes       int64   `json:"live_minutes"`
	PhotoUnits        int     `json:"photo_units"`
	VideoUnits        int     `json:"video_units"`
}

func (h *Handler) listPaymentOrders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := 25, 0
	for k, v := range q {
		if (k != "limit" && k != "offset") || len(v) != 1 {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	var err error
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	if q.Has("offset") {
		offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	rows, err := h.usecase.ListPaymentOrders(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), limit, offset)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := []orderSummary{}
	for _, o := range rows {
		s := orderSummary{ID: o.ID, Plan: o.PlanName, AmountVND: o.AmountVND, Status: string(o.Status), CreatedAt: o.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"), CreditGrantMS: o.CreditGrantMS, CreditGrantStatus: string(o.CreditGrantStatus),
			LiveMinutes: o.CreditGrantMS / 60000, PhotoUnits: o.PhotoUnits, VideoUnits: o.VideoUnits}
		if o.PaidAt != nil {
			v := o.PaidAt.UTC().Format("2006-01-02T15:04:05Z07:00")
			s.PaidAt = &v
		}
		out = append(out, s)
	}
	w.Header().Set("Cache-Control", "no-store")
	response.JSON(w, r, 200, map[string]any{"orders": out, "limit": limit, "offset": offset, "has_more": hasMore})
}

var receiptTemplate = template.Must(template.New("receipt").Parse(`<!doctype html><html lang="vi"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Biên nhận Livento</title><style>body{font:16px system-ui;max-width:700px;margin:40px auto;padding:20px;line-height:1.6}dt{font-weight:bold}dd{margin:0 0 16px;overflow-wrap:anywhere}</style><h1>Biên nhận giao dịch Livento</h1><p>Chứng từ xác nhận giao dịch. Không phải hóa đơn VAT.</p><dl><dt>Mã giao dịch</dt><dd>{{.ID}}</dd><dt>Gói</dt><dd>{{.PlanName}}</dd><dt>Đã thanh toán</dt><dd>{{.AmountVND}} VND</dd><dt>Thời điểm thanh toán</dt><dd>{{.PaidAtLabel}}</dd><dt>Phút live theo đơn</dt><dd>{{.CreditMinutes}} phút</dd><dt>Trạng thái cộng vào tài khoản</dt><dd>{{.CreditStatusLabel}}</dd></dl><p>Giữ mã giao dịch khi liên hệ hỗ trợ.</p></html>`))

func (h *Handler) paymentReceipt(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.Query()) != 0 {
		h.handleError(w, r, domain.ErrInvalidInput)
		return
	}
	order, err := h.usecase.GetPaymentOrder(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "orderID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	if order.Status != "paid" || order.PaidAt == nil {
		response.Error(w, r, 409, "RECEIPT_NOT_AVAILABLE", "Biên nhận chỉ có sau khi xác nhận thanh toán.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="livento-receipt-`+order.ID+`.html"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	status := map[string]string{"pending": "Đang chờ cộng vào tài khoản", "granted": "Đã cộng vào tài khoản", "failed": "Cần đối soát"}[order.CreditGrantStatus]
	if status == "" {
		status = "Chưa có dữ liệu"
	}
	view := struct {
		ID, PlanName, PaidAtLabel, CreditStatusLabel string
		AmountVND, CreditMinutes                     int64
	}{order.ID, order.PlanName, order.PaidAt.UTC().Format("2006-01-02 15:04:05 UTC"), status, order.AmountVND, order.CreditGrantMS / 60000}
	_ = receiptTemplate.Execute(w, view)
}
