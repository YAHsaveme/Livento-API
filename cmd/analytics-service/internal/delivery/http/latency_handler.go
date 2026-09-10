package httpdelivery

import (
	"net/http"
	"strings"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (h *Handler) latency(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.metrics.Latency(r.Context(), tenantID, domain.LatencyQuery{
		Period: period, SessionID: strings.TrimSpace(r.URL.Query().Get("session_id")),
		ModelID:  strings.TrimSpace(r.URL.Query().Get("model_id")),
		Interval: strings.TrimSpace(r.URL.Query().Get("interval")),
	})
	h.writeResult(w, result, err)
}
