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

// CreditWalletHandler serves the internal credit wallet routes (photo/video credit, separate from live minutes).
// Same internal-secret scheme as the live-credit routes; there is no merchant-facing route yet.
type CreditWalletHandler struct {
	store usecase.CreditWalletStore
	auth  *LiveCreditHandler // only its authorizeInternal check is used
}

func NewCreditWalletHandler(store usecase.CreditWalletStore, internalSecret string) *CreditWalletHandler {
	return &CreditWalletHandler{store: store, auth: NewLiveCreditHandler(nil, internalSecret)}
}

type walletGrantDTO struct {
	AvailableAt *time.Time `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	TenantID    string     `json:"tenant_id"`
	Amount      int64      `json:"amount"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
}

type walletConsumeDTO struct {
	TenantID   string `json:"tenant_id"`
	Amount     int64  `json:"amount"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

type walletRefundDTO struct {
	TenantID   string `json:"tenant_id"`
	ConsumeKey string `json:"consume_key"`
	Amount     int64  `json:"amount"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
	RefundKey  string `json:"refund_key"`
	// FenceIfMissing: see usecase.CreditWalletRefund. Default false.
	FenceIfMissing bool `json:"fence_if_missing"`
}

func (h *CreditWalletHandler) Grant(w http.ResponseWriter, r *http.Request) {
	var in walletGrantDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Grant(r.Context(), usecase.CreditWalletGrant{TenantID: in.TenantID, Amount: in.Amount, Key: in.GrantKey,
		Actor: in.ActorID, Reason: in.Reason, AvailableAt: in.AvailableAt, ExpiresAt: in.ExpiresAt})
	h.finish(w, r, in.TenantID, replayed, err)
}

func (h *CreditWalletHandler) Consume(w http.ResponseWriter, r *http.Request) {
	var in walletConsumeDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Consume(r.Context(), usecase.CreditWalletConsume{TenantID: in.TenantID, Amount: in.Amount, Key: in.RequestKey,
		Actor: in.ActorID, Reason: in.Reason})
	h.finish(w, r, in.TenantID, replayed, err)
}

func (h *CreditWalletHandler) Refund(w http.ResponseWriter, r *http.Request) {
	var in walletRefundDTO
	if !h.read(w, r, &in) {
		return
	}
	replayed, err := h.store.Refund(r.Context(), usecase.CreditWalletRefund{TenantID: in.TenantID, ConsumeKey: in.ConsumeKey, Amount: in.Amount,
		Key: in.RefundKey, Actor: in.ActorID, Reason: in.Reason, FenceIfMissing: in.FenceIfMissing})
	h.finish(w, r, in.TenantID, replayed, err)
}

type walletClawbackDTO struct {
	TenantID   string `json:"tenant_id"`
	GrantKey   string `json:"grant_key"`
	RequestKey string `json:"request_key"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
}

// Clawback takes back the unspent credit of one purchased grant; the answer states what was granted and what was recovered.
func (h *CreditWalletHandler) Clawback(w http.ResponseWriter, r *http.Request) {
	var in walletClawbackDTO
	if !h.read(w, r, &in) {
		return
	}
	store, ok := h.store.(usecase.CreditWalletClawbacker)
	if !ok {
		h.writeError(w, r, usecase.ErrCreditWalletInvalid)
		return
	}
	out, err := store.Clawback(r.Context(), usecase.CreditWalletClawback{TenantID: in.TenantID, GrantKey: in.GrantKey, Key: in.RequestKey, Actor: in.ActorID, Reason: in.Reason})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

// Summary answers GET /internal/v1/credit-wallet/tenants/{tenantID}/summary.
func (h *CreditWalletHandler) Summary(w http.ResponseWriter, r *http.Request) {
	if !h.auth.authorizeInternal(w, r) {
		return
	}
	summary, err := h.store.Summary(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, summary)
}

func (h *CreditWalletHandler) read(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !h.auth.authorizeInternal(w, r) {
		return false
	}
	if err := decodeJSON(w, r, dst); err != nil {
		response.Error(w, r, http.StatusBadRequest, "CREDIT_WALLET_INVALID", "Invalid credit wallet request.")
		return false
	}
	return true
}

// finish answers a write with the new balance and whether the key was a replay.
func (h *CreditWalletHandler) finish(w http.ResponseWriter, r *http.Request, tenantID string, replayed bool, err error) {
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	summary, err := h.store.Summary(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"balance": summary.Balance, "replayed": replayed})
}

func (h *CreditWalletHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usecase.ErrCreditWalletInvalid):
		response.Error(w, r, http.StatusBadRequest, "CREDIT_WALLET_INVALID", "Invalid credit wallet request.")
	case errors.Is(err, usecase.ErrCreditWalletInsufficient):
		response.Error(w, r, http.StatusConflict, "CREDIT_WALLET_INSUFFICIENT", "Not enough credit.")
	case errors.Is(err, usecase.ErrCreditWalletConflict):
		response.Error(w, r, http.StatusConflict, "CREDIT_WALLET_KEY_CONFLICT", "The key was already used with different content.")
	case errors.Is(err, usecase.ErrCreditWalletNotRefundable):
		response.Error(w, r, http.StatusConflict, "CREDIT_WALLET_NOT_REFUNDABLE", "The refund exceeds what the consumption can still return.")
	case errors.Is(err, usecase.ErrCreditWalletFenced):
		response.Error(w, r, http.StatusConflict, "CREDIT_CONSUMPTION_FENCED", "The consumption key was closed by a refund; nothing was charged.")
	case errors.Is(err, usecase.ErrCreditWalletNotFound):
		response.Error(w, r, http.StatusNotFound, "CREDIT_WALLET_CONSUMPTION_NOT_FOUND", "No such consumption.")
	default:
		response.Error(w, r, http.StatusInternalServerError, "CREDIT_WALLET_INTERNAL_ERROR", "Credit wallet request could not be processed.")
	}
}
