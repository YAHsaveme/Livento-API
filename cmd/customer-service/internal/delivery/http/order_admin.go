package httpdelivery

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/response"
)

// WithOrderAdmin enables the operator order commands (without it the routes answer 503).
func (h *Handler) WithOrderAdmin(a *usecase.OrderAdmin) *Handler {
	h.orderAdmin = a
	return h
}

// Internal-secret routes called by platform-admin-service, which already authenticated the operator and names it in
// X-Livento-Operator; guarded by LIVENTO_INTERNAL_SERVICE_SECRET like the other admin commands.
func (h *Handler) registerOrderAdmin(router chi.Router) {
	router.With(admincommand.RequireInternal).Post("/internal/v1/admin/orders/{orderID}/cancel", h.adminCancelOrder)
	router.With(admincommand.RequireInternal).Post("/internal/v1/admin/orders/{orderID}/refund", h.adminRefundOrder)
}

func strictBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	return dec.Decode(into) == nil && dec.Decode(&struct{}{}) == io.EOF
}

func (h *Handler) adminCancelOrder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if h.orderAdmin == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "ORDER_ADMIN_UNAVAILABLE", "Order commands are not enabled")
		return
	}
	if !strictBody(w, r, &in) {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Dữ liệu chưa hợp lệ")
		return
	}
	out, err := h.orderAdmin.Cancel(r.Context(), chi.URLParam(r, "orderID"), r.Header.Get("X-Livento-Operator"), in.Reason)
	if err != nil {
		h.orderAdminError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *Handler) adminRefundOrder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AmountVND         int64  `json:"amount_vnd"`
		Reason            string `json:"reason"`
		ProviderReference string `json:"provider_reference"`
		// AcknowledgeUsedUnits overrides REFUND_UNITS_ALREADY_USED; it needs a reason of at least 10 characters.
		AcknowledgeUsedUnits bool `json:"acknowledge_used_units"`
	}
	if h.orderAdmin == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "ORDER_ADMIN_UNAVAILABLE", "Order commands are not enabled")
		return
	}
	if !strictBody(w, r, &in) {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Dữ liệu chưa hợp lệ")
		return
	}
	out, err := h.orderAdmin.Refund(r.Context(), domain.OrderRefundInput{OrderID: chi.URLParam(r, "orderID"),
		Operator: r.Header.Get("X-Livento-Operator"), Reason: in.Reason, ProviderReference: in.ProviderReference, AmountVND: in.AmountVND, AcknowledgeUsedUnits: in.AcknowledgeUsedUnits})
	if err != nil {
		h.orderAdminError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *Handler) orderAdminError(w http.ResponseWriter, r *http.Request, err error) {
	var state *domain.OrderStateError
	switch {
	case errors.As(err, &state):
		msg := "Đơn hàng không ở trạng thái cho phép thao tác này"
		switch state.Code {
		case domain.RefundUnitsAlreadyUsed:
			msg = "Khách đã dùng một phần quyền lợi của đơn này; cần acknowledge_used_units=true kèm lý do tối thiểu 10 ký tự để vẫn hoàn tiền"
		case domain.RefundMediaOrderOpen:
			msg = "Khách còn đơn ảnh/video đang xử lý dùng quyền lợi của đơn này; chờ giao hoặc hủy đơn đó trước"
		}
		response.Error(w, r, http.StatusConflict, state.Code, msg)
	case errors.Is(err, domain.ErrRefundOverrideReason):
		response.Error(w, r, http.StatusUnprocessableEntity, "REFUND_OVERRIDE_REASON_REQUIRED", "Hoàn tiền khi quyền lợi đã dùng cần lý do tối thiểu 10 ký tự")
	case errors.Is(err, domain.ErrRefundAmount):
		response.Error(w, r, http.StatusUnprocessableEntity, "REFUND_AMOUNT_MUST_EQUAL_ORDER", "Chỉ ghi nhận hoàn tiền toàn phần: số tiền phải bằng số tiền đơn hàng")
	case errors.Is(err, domain.ErrTenantLiveSessionActive):
		// The refund is recorded and pending: repeat the same command once the live session has ended.
		response.Error(w, r, http.StatusConflict, "TENANT_LIVE_SESSION_ACTIVE", "Khách đang có phiên live hoặc phiên chưa quyết toán; thử lại sau khi phiên kết thúc")
	case usecase.IsClawbackUnavailable(err):
		// The refund is recorded and pending: the same command resumes it.
		response.Error(w, r, http.StatusServiceUnavailable, "REFUND_CLAWBACK_UNAVAILABLE", "Đã ghi nhận hoàn tiền nhưng chưa thu hồi được quyền lợi; gửi lại cùng lệnh để tiếp tục")
	default:
		h.handleError(w, r, err)
	}
}
