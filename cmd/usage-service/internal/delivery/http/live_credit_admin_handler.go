package httpdelivery

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// Group 3A internal routes for the platform administrator: deduct live minutes and read the minute wallet (lots with their
// source key and recent movements). Same internal secret as every other internal live-credit route. They are optional
// on the application (the real LiveCreditLeases implements both), so existing stubs keep compiling.

type minuteDeductor interface {
	Deduct(ctx context.Context, in usecase.DeductInput) (int64, bool, error)
}

type minuteAdminViewer interface {
	AdminView(ctx context.Context, tenantID string, limit int) (usecase.LiveCreditAdminView, error)
}

type deductRequestDTO struct {
	TenantID  string `json:"tenant_id"`
	AmountMS  int64  `json:"amount_ms"`
	ActorID   string `json:"actor_id"`
	Reason    string `json:"reason"`
	DeductKey string `json:"deduct_key"`
}

// Deduct answers POST /internal/v1/live-credits/deductions.
func (h *LiveCreditHandler) Deduct(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	svc, ok := h.service.(minuteDeductor)
	if !ok {
		response.Error(w, r, http.StatusNotImplemented, "LIVE_CREDIT_UNSUPPORTED", "Deduction is not supported.")
		return
	}
	var in deductRequestDTO
	if err := decodeJSON(w, r, &in); err != nil {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid deduction request.")
		return
	}
	balance, replayed, err := svc.Deduct(r.Context(), usecase.DeductInput{TenantID: in.TenantID, AmountMS: in.AmountMS, Actor: in.ActorID, Reason: in.Reason, Key: in.DeductKey})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"balance_ms": balance, "replayed": replayed})
}

// AdminView answers GET /internal/v1/live-credits/tenants/{tenantID}/admin-view?kind=photo|video&limit=.
func (h *LiveCreditHandler) AdminView(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	svc, ok := h.service.(minuteAdminViewer)
	if !ok {
		response.Error(w, r, http.StatusNotImplemented, "LIVE_CREDIT_UNSUPPORTED", "The admin view is not supported.")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	view, err := svc.AdminView(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")), limit)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, view)
}

// AdminView answers GET /internal/v1/unit-wallet/tenants/{tenantID}/admin-view?kind=photo|video&limit=.
func (h *UnitWalletHandler) AdminView(w http.ResponseWriter, r *http.Request) {
	if !h.auth.authorizeInternal(w, r) {
		return
	}
	viewer, ok := h.store.(usecase.UnitWalletAdminViewer)
	if !ok {
		response.Error(w, r, http.StatusNotImplemented, "UNIT_WALLET_UNSUPPORTED", "The admin view is not supported.")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	view, err := viewer.AdminView(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")), usecase.UnitKind(r.URL.Query().Get("kind")), limit)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, view)
}
