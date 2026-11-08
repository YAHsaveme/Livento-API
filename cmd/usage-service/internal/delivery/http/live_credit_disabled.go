package httpdelivery

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// LiveCreditsDisabledSummary answers the tenant summary route while Live Credit is off and
// LIVENTO_MERCHANT_OUTCOMES_ENABLED is on (P0-FB-021 A3). The explicit LIVE_CREDITS_DISABLED code lets a
// client tell "not enabled" from an outage (LIVE_CREDIT_INTERNAL_ERROR / 5xx without this code). It reads
// and writes nothing, and keeps the same tenant check as the real summary.
func LiveCreditsDisabledSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if tenantID == "" || !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_ACCESS_DENIED", "You do not have access to this workspace.")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.Error(w, r, http.StatusServiceUnavailable, "LIVE_CREDITS_DISABLED", "Live minutes are not enabled.")
}
