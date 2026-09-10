package httpdelivery

import (
	"net/http"
	"strings"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (h *Handler) cost(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.metrics.Cost(r.Context(), tenantID, domain.CostQuery{
		Period: period, SessionID: strings.TrimSpace(r.URL.Query().Get("session_id")),
		GroupBy:  strings.TrimSpace(r.URL.Query().Get("group_by")),
		Interval: strings.TrimSpace(r.URL.Query().Get("interval")),
	})
	h.writeResult(w, result, err)
}
