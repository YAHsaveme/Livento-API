package http

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// SetOrderTracking wires "chốt qua comment" (LIVENTO_ORDER_TRACKING_ENABLED). Unset (the default) every route
// answers 404 ORDER_TRACKING_DISABLED and does no work.
func (h *AIRuntimeHandler) SetOrderTracking(svc *usecase.OrderTrackingService) {
	if h != nil {
		h.orders = svc
	}
}

var (
	orderReadRoles  = map[string]bool{"owner": true, "admin": true, "operator": true}
	orderWriteRoles = map[string]bool{"owner": true, "admin": true}
)

func (h *AIRuntimeHandler) orderGate(w http.ResponseWriter, r *http.Request, roles map[string]bool) (string, string, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.orders == nil {
		response.Error(w, r, http.StatusNotFound, "ORDER_TRACKING_DISABLED", "order tracking is not enabled")
		return "", "", false
	}
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return "", "", false
	}
	if !roles[middleware.GetTenantRole(r.Context())] {
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "this workspace role cannot use order tracking")
		return "", "", false
	}
	return tenantID, sessionID, true
}

func (h *AIRuntimeHandler) GetOrderTracking(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, ok := h.orderGate(w, r, orderReadRoles)
	if !ok {
		return
	}
	out, err := h.orders.Read(r.Context(), tenantID, sessionID)
	if err != nil {
		writeOrderTrackingError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) GetOrderTrackingSettings(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, ok := h.orderGate(w, r, orderReadRoles)
	if !ok {
		return
	}
	out, err := h.orders.GetSettings(r.Context(), tenantID, sessionID)
	if err != nil {
		writeOrderTrackingError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) PutOrderTrackingSettings(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, ok := h.orderGate(w, r, orderWriteRoles)
	if !ok {
		return
	}
	var in domain.OrderSettingsInput
	if err := decodeRuntimeJSON(r, &in, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Dữ liệu gửi lên không hợp lệ.")
		return
	}
	out, err := h.orders.PutSettings(r.Context(), tenantID, sessionID, in)
	if err != nil {
		writeOrderTrackingError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func writeOrderTrackingError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrOrderTrackingValidation):
		message := strings.TrimPrefix(err.Error(), domain.ErrOrderTrackingValidation.Error()+": ")
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", message)
	case errors.Is(err, domain.ErrOrderTrackingSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "SESSION_NOT_FOUND", "Không tìm thấy phiên live.")
	case errors.Is(err, domain.ErrOrderTrackingLocked):
		response.Error(w, r, http.StatusConflict, "ORDER_TRACKING_LOCKED", "Phiên đã bắt đầu live hoặc đã kết thúc: không đổi được mã chốt nữa.")
	case errors.Is(err, domain.ErrOrderTrackingExpired):
		response.Error(w, r, http.StatusGone, "ORDER_TRACKING_EXPIRED", "Dữ liệu chốt qua comment của phiên này đã hết hạn lưu.")
	default:
		response.Error(w, r, http.StatusServiceUnavailable, "ORDER_TRACKING_UNAVAILABLE", "Chưa tải được dữ liệu chốt qua comment.")
	}
}

// GetOrderClosers lists who closed (name, author id, comment link) for the shop team. Same roles as the counts.
func (h *AIRuntimeHandler) GetOrderClosers(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, ok := h.orderGate(w, r, orderReadRoles)
	if !ok {
		return
	}
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "limit phải là số nguyên dương.")
			return
		}
		limit = n
	}
	out, err := h.orders.ListClosers(r.Context(), tenantID, sessionID, limit)
	if err != nil {
		writeOrderTrackingError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

// DeleteOrderClosers erases closer identities on request: one author (?author_id=) or, without it, the whole
// session's. Counts stay. Owner/admin only.
func (h *AIRuntimeHandler) DeleteOrderClosers(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, ok := h.orderGate(w, r, orderWriteRoles)
	if !ok {
		return
	}
	deleted, err := h.orders.DeleteClosers(r.Context(), tenantID, sessionID, r.URL.Query().Get("author_id"))
	if err != nil {
		writeOrderTrackingError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]int64{"deleted": deleted})
}
