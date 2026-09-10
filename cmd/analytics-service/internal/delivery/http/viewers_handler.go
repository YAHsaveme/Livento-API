package httpdelivery

import (
	"net/http"
	"strings"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (h *Handler) viewers(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.metrics.Viewers(r.Context(), tenantID, domain.ViewerQuery{
		Period: period, SessionID: strings.TrimSpace(r.URL.Query().Get("session_id")),
		Platform: strings.TrimSpace(r.URL.Query().Get("platform")),
		Interval: strings.TrimSpace(r.URL.Query().Get("interval")),
	})
	h.writeResult(w, result, err)
}
