package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

func WithProductUsageService(service *usecase.ProductUsageService) HandlerOption {
	return func(h *Handler) { h.productUsage = service }
}
func (h *Handler) ProductConsent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.productEnabled(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.productTimeout())
	defer cancel()
	var c domain.ProductConsent
	var err error
	if r.Method == http.MethodGet {
		c, err = h.productUsage.Consent(ctx, pkgmiddleware.GetUserID(ctx))
	} else {
		var input struct {
			Status        string `json:"status"`
			PolicyVersion string `json:"policy_version,omitempty"`
		}
		if !decodeProductJSON(w, r, &input, 1024) {
			return
		}
		c, err = h.productUsage.SetConsent(ctx, pkgmiddleware.GetUserID(ctx), input.Status, input.PolicyVersion)
	}
	h.productResult(w, c, err)
}
func (h *Handler) ProductEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.productEnabled(w) {
		return
	}
	tenant := chi.URLParam(r, "tenantID")
	_, ok, err := pkgmiddleware.CurrentWorkspaceRole(r, tenant)
	if err != nil {
		writeError(w, 503, "WORKSPACE_MEMBERSHIP_UNAVAILABLE", "Workspace membership is unavailable")
		return
	}
	if !ok {
		writeError(w, 403, "WORKSPACE_FORBIDDEN", "Current workspace membership required")
		return
	}
	if privacyOptOut(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var b domain.ProductUsageBatch
	if !decodeProductJSON(w, r, &b, 32<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.productTimeout())
	defer cancel()
	accepted, err := h.productUsage.Collect(ctx, pkgmiddleware.GetUserID(ctx), tenant, b)
	h.productResult(w, map[string]int{"accepted": accepted}, err)
}
func (h *Handler) productEnabled(w http.ResponseWriter) bool {
	if h.productUsage == nil {
		writeError(w, 503, "PRODUCT_USAGE_DISABLED", "Studio measurement is disabled")
		return false
	}
	return true
}

// productAdminEnabled answers internal admin report routes: 404 (not 503) when the producer is off, so
// the admin bridge can tell "not enabled" from a real outage.
func (h *Handler) productAdminEnabled(w http.ResponseWriter) bool {
	if h.productUsage == nil {
		writeError(w, 404, "PRODUCT_USAGE_DISABLED", "Studio measurement is disabled")
		return false
	}
	return true
}
func (h *Handler) productTimeout() time.Duration { return 4 * time.Second }
func (h *Handler) productResult(w http.ResponseWriter, result any, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidProductUsage):
		writeError(w, 400, "INVALID_PRODUCT_USAGE", "Invalid Studio measurement payload")
	case errors.Is(err, domain.ErrProductConsentRequired):
		writeError(w, 403, "PRODUCT_USAGE_CONSENT_REQUIRED", "Current Studio consent required")
	case err != nil:
		writeError(w, 503, "PRODUCT_USAGE_UNAVAILABLE", "Studio measurement storage is unavailable")
	default:
		h.writeResult(w, result, nil)
	}
}
func decodeProductJSON(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, 415, "PRODUCT_USAGE_JSON_REQUIRED", "application/json required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err = d.Decode(out)
	if err == nil {
		err = ensureJSONEOF(d)
	}
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeError(w, 413, "PRODUCT_USAGE_BODY_TOO_LARGE", "Payload too large")
		} else {
			writeError(w, 400, "INVALID_PRODUCT_USAGE", "Invalid Studio measurement payload")
		}
		return false
	}
	return true
}
