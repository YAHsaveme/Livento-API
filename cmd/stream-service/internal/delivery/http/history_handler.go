package httpdelivery

import (
	"errors"
	"net/http"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

// WithHistory enables GET /workspaces/{tenantID}/streams/history (read-only, any member of the workspace).
func (h *StreamHandler) WithHistory(repo domain.HistoryRepository) *StreamHandler {
	h.history = repo
	return h
}

// ListHistory handles GET /workspaces/{tenantID}/streams/history?from&to&status&limit&cursor.
// It only ever reads the caller's own tenant; the response carries no viewer data.
func (h *StreamHandler) ListHistory(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	from, ok := parseTimeQuery(w, r, "from")
	if !ok {
		return
	}
	to, ok := parseTimeQuery(w, r, "to")
	if !ok {
		return
	}
	cursor, err := domain.DecodeHistoryCursor(r.URL.Query().Get("cursor"))
	if errors.Is(err, domain.ErrStaleHistoryCursor) {
		response.Error(w, r, http.StatusBadRequest, "HISTORY_CURSOR_STALE", "Danh sách đã được cập nhật, hãy tải lại.")
		return
	}
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "cursor is invalid")
		return
	}
	filter := domain.HistoryFilter{
		TenantID: tenantID,
		Status:   domain.StreamStatus(r.URL.Query().Get("status")),
		Limit:    parseIntQuery(r, "limit", domain.HistoryDefaultLimit),
		Cursor:   cursor,
	}
	if from != nil {
		filter.From = *from
	}
	if to != nil {
		filter.To = *to
	}
	filter, err = domain.NormalizeHistoryFilter(filter, time.Now().UTC())
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	result, err := h.history.ListHistory(r.Context(), filter)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidHistoryQuery) {
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Không tải được lịch sử live")
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}
