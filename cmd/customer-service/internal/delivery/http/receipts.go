package httpdelivery

import (
	"errors"
	"mime"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// Receipts (OC3 ADR-005). Customers: the purchaser of an order, or a workspace owner/admin, may list and download the
// workspace's ISSUED receipts; everyone else gets 404. Operators: an authorized finance reader downloads through the
// owner route. Every download is logged by the repository in the same transaction.

const GrantFinanceRead = "LIVENTO_PLATFORM_ADMIN_FINANCE_READ_SUBJECTS"

func (h *Handler) WithReceipts(r *usecase.Receipts) *Handler {
	h.receipts = r
	return h
}

func (h *Handler) registerReceipts(router chi.Router) {
	router.With(admincommand.RequireInternal).Get("/internal/v1/admin/finance/receipts/{id}/pdf", h.adminReceiptPDF)
}

type receiptSummary struct {
	ID        string  `json:"id"`
	Number    string  `json:"receipt_number"`
	Kind      string  `json:"kind"`
	OrderID   string  `json:"order_id"`
	Status    string  `json:"status"`
	AmountVND int64   `json:"amount_vnd"`
	CreatedAt string  `json:"created_at"`
	IssuedAt  *string `json:"issued_at"`
	Related   string  `json:"related_receipt_id,omitempty"`
}

func (h *Handler) listReceipts(w http.ResponseWriter, r *http.Request) {
	if h.receipts == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "RECEIPTS_UNAVAILABLE", "Chứng từ chưa sẵn sàng")
		return
	}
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
		if limit, err = strconv.Atoi(q.Get("limit")); err != nil {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	if q.Has("offset") {
		if offset, err = strconv.Atoi(q.Get("offset")); err != nil {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	rows, err := h.receipts.List(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), limit+1, offset)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := []receiptSummary{}
	for _, rc := range rows {
		s := receiptSummary{ID: rc.ID, Number: rc.Number, Kind: rc.Kind, OrderID: rc.OrderID, Status: rc.Status, AmountVND: rc.AmountVND,
			CreatedAt: rc.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"), Related: rc.RelatedReceiptID}
		if rc.IssuedAt != nil {
			v := rc.IssuedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
			s.IssuedAt = &v
		}
		out = append(out, s)
	}
	w.Header().Set("Cache-Control", "no-store")
	response.JSON(w, r, http.StatusOK, map[string]any{"receipts": out, "limit": limit, "offset": offset, "has_more": hasMore})
}

func writeReceiptPDF(w http.ResponseWriter, rc domain.Receipt) {
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Length", strconv.Itoa(len(rc.PDF)))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "LIVENTO-" + rc.Number + ".pdf"}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rc.PDF)
}

func (h *Handler) receiptPDF(w http.ResponseWriter, r *http.Request) {
	if h.receipts == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "RECEIPTS_UNAVAILABLE", "Chứng từ chưa sẵn sàng")
		return
	}
	if len(r.URL.Query()) != 0 {
		h.handleError(w, r, domain.ErrInvalidInput)
		return
	}
	rc, err := h.receipts.PDF(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "receiptID"))
	if errors.Is(err, domain.ErrNotFound) {
		response.Error(w, r, http.StatusNotFound, "RECEIPT_NOT_FOUND", "Không tìm thấy chứng từ")
		return
	}
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	writeReceiptPDF(w, rc)
}

func (h *Handler) adminReceiptPDF(w http.ResponseWriter, r *http.Request) {
	if h.receipts == nil {
		admincommand.Reply(w, http.StatusServiceUnavailable, map[string]string{"code": "RECEIPTS_UNAVAILABLE"})
		return
	}
	a, status := h.financeActor(r, GrantFinanceRead)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	rc, err := h.receipts.AdminPDF(r.Context(), a, chi.URLParam(r, "id"))
	if err != nil {
		financeError(w, err)
		return
	}
	writeReceiptPDF(w, rc)
}
