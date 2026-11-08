package httpdelivery

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// UnitWalletHandler serves the internal unit wallet routes (photo units and video units, separate from live minutes).
// Same internal-secret scheme as the live-credit routes; there is no merchant-facing route yet.
type UnitWalletHandler struct {
	store usecase.UnitWalletStore
	auth  *LiveCreditHandler // only its authorizeInternal check is used
}

func NewUnitWalletHandler(store usecase.UnitWalletStore, internalSecret string) *UnitWalletHandler {
	return &UnitWalletHandler{store: store, auth: NewLiveCreditHandler(nil, internalSecret)}
}

type walletGrantDTO struct {
	UnitKind    string     `json:"unit_kind"`
	AvailableAt *time.Time `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	TenantID    string     `json:"tenant_id"`
	Amount      int64      `json:"amount"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
}

type walletConsumeDTO struct {
	UnitKind   string `json:"unit_kind"`
	TenantID   string `json:"tenant_id"`
	Amount     int64  `json:"amount"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

type walletRefundDTO struct {
	UnitKind   string `json:"unit_kind"`
	TenantID   string `json:"tenant_id"`
	ConsumeKey string `json:"consume_key"`
	Amount     int64  `json:"amount"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
	RefundKey  string `json:"refund_key"`
	// FenceIfMissing: see usecase.UnitWalletRefund. Default false.
	FenceIfMissing bool `json:"fence_if_missing"`
}

func (h *UnitWalletHandler) Grant(w http.ResponseWriter, r *http.Request) {
	var in walletGrantDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Grant(r.Context(), usecase.UnitWalletGrant{Kind: usecase.UnitKind(in.UnitKind), TenantID: in.TenantID, Amount: in.Amount, Key: in.GrantKey,
		Actor: in.ActorID, Reason: in.Reason, AvailableAt: in.AvailableAt, ExpiresAt: in.ExpiresAt})
	h.finish(w, r, in.TenantID, usecase.UnitKind(in.UnitKind), replayed, err)
}

func (h *UnitWalletHandler) Consume(w http.ResponseWriter, r *http.Request) {
	var in walletConsumeDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Consume(r.Context(), usecase.UnitWalletConsume{Kind: usecase.UnitKind(in.UnitKind), TenantID: in.TenantID, Amount: in.Amount, Key: in.RequestKey,
		Actor: in.ActorID, Reason: in.Reason})
	h.finish(w, r, in.TenantID, usecase.UnitKind(in.UnitKind), replayed, err)
}

func (h *UnitWalletHandler) Refund(w http.ResponseWriter, r *http.Request) {
	var in walletRefundDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Refund(r.Context(), usecase.UnitWalletRefund{Kind: usecase.UnitKind(in.UnitKind), TenantID: in.TenantID, ConsumeKey: in.ConsumeKey, Amount: in.Amount,
		Key: in.RefundKey, Actor: in.ActorID, Reason: in.Reason, FenceIfMissing: in.FenceIfMissing})
	h.finish(w, r, in.TenantID, usecase.UnitKind(in.UnitKind), replayed, err)
}

type walletClawbackDTO struct {
	UnitKind   string `json:"unit_kind"`
	TenantID   string `json:"tenant_id"`
	GrantKey   string `json:"grant_key"`
	RequestKey string `json:"request_key"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
}

// Clawback takes back the unspent units of one purchased grant; the answer states what was granted and what was recovered.
func (h *UnitWalletHandler) Clawback(w http.ResponseWriter, r *http.Request) {
	var in walletClawbackDTO
	if !h.read(w, r, &in) {
		return
	}
	store, ok := h.store.(usecase.UnitWalletClawbacker)
	if !ok {
		h.writeError(w, r, usecase.ErrUnitWalletInvalid)
		return
	}
	out, err := store.Clawback(r.Context(), usecase.UnitWalletClawback{Kind: usecase.UnitKind(in.UnitKind), TenantID: in.TenantID, GrantKey: in.GrantKey, Key: in.RequestKey, Actor: in.ActorID, Reason: in.Reason})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

// Summary answers GET /internal/v1/unit-wallet/tenants/{tenantID}/summary with one balance per kind: {photo: {...}, video: {...}}.
func (h *UnitWalletHandler) Summary(w http.ResponseWriter, r *http.Request) {
	if !h.auth.authorizeInternal(w, r) {
		return
	}
	tenant := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	out := map[string]usecase.UnitWalletSummary{}
	for _, kind := range usecase.UnitKinds {
		summary, err := h.store.Summary(r.Context(), tenant, kind)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		out[string(kind)] = summary
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *UnitWalletHandler) read(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !h.auth.authorizeInternal(w, r) {
		return false
	}
	if err := decodeJSON(w, r, dst); err != nil {
		response.Error(w, r, http.StatusBadRequest, "UNIT_WALLET_INVALID", "Invalid unit wallet request.")
		return false
	}
	return true
}

// finish answers a write with the new balance and whether the key was a replay.
func (h *UnitWalletHandler) finish(w http.ResponseWriter, r *http.Request, tenantID string, kind usecase.UnitKind, replayed bool, err error) {
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	summary, err := h.store.Summary(r.Context(), tenantID, kind)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"unit_kind": string(kind), "balance": summary.Balance, "replayed": replayed})
}

func (h *UnitWalletHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usecase.ErrUnitWalletInvalid):
		response.Error(w, r, http.StatusBadRequest, "UNIT_WALLET_INVALID", "Invalid unit wallet request.")
	case errors.Is(err, usecase.ErrUnitWalletInsufficient):
		response.Error(w, r, http.StatusConflict, "UNIT_WALLET_INSUFFICIENT", "Not enough units of this kind.")
	case errors.Is(err, usecase.ErrUnitWalletConflict):
		response.Error(w, r, http.StatusConflict, "UNIT_WALLET_KEY_CONFLICT", "The key was already used with different content.")
	case errors.Is(err, usecase.ErrUnitWalletNotRefundable):
		response.Error(w, r, http.StatusConflict, "UNIT_WALLET_NOT_REFUNDABLE", "The refund exceeds what the consumption can still return.")
	case errors.Is(err, usecase.ErrUnitWalletFenced):
		response.Error(w, r, http.StatusConflict, "UNIT_CONSUMPTION_FENCED", "The consumption key was closed by a refund; nothing was charged.")
	case errors.Is(err, usecase.ErrUnitWalletNotFound):
		response.Error(w, r, http.StatusNotFound, "UNIT_WALLET_CONSUMPTION_NOT_FOUND", "No such consumption.")
	default:
		response.Error(w, r, http.StatusInternalServerError, "UNIT_WALLET_INTERNAL_ERROR", "Unit wallet request could not be processed.")
	}
}
