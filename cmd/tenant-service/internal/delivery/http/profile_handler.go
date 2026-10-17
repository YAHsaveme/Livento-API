package httpdelivery

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// GetProfile handles GET /workspaces/{tenantID}/profile (any member).
func (h *TenantHandler) GetProfile(w http.ResponseWriter, r *http.Request) {
	profile, err := h.usecase.GetProfile(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, profile)
}

// UpdateProfile handles PUT /workspaces/{tenantID}/profile (owner/admin). Unknown fields are refused.
func (h *TenantHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	var req domain.UpdateProfileRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Dữ liệu hồ sơ không hợp lệ")
		return
	}
	profile, err := h.usecase.UpdateProfile(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"), &req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, profile)
}

// ListAuditEvents handles GET /workspaces/{tenantID}/audit-events?limit=&before= (owner/admin).
func (h *TenantHandler) ListAuditEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, err := h.usecase.ListAuditEvents(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"), limit, r.URL.Query().Get("before"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"events": events})
}
