package httpdelivery

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// LiveCreditApplication is the use-case surface the handler needs.
type LiveCreditApplication interface {
	IssueLease(context.Context, usecase.LeaseRequest) (usecase.LeaseDecision, error)
	Grant(ctx context.Context, tenantID string, amountMS int64, actor, reason, key string) (int64, bool, error)
	GrantWithBasis(ctx context.Context, in usecase.GrantInput) (int64, bool, error)
	Summary(context.Context, string) (usecase.LiveCreditSummary, error)
	GoLiveCheck(context.Context, string) (usecase.GoLiveCheck, error)
	RecordLiveness(ctx context.Context, id domain.LiveCreditIdentity, observedAt time.Time) error
}

// LiveCreditHandler serves the internal lease and grant routes (internal secret, same scheme as
// the budget routes: constant-time compare, an empty secret refuses every call) and the tenant
// summary route.
type LiveCreditHandler struct {
	service        LiveCreditApplication
	internalSecret string
}

func NewLiveCreditHandler(service LiveCreditApplication, internalSecret string) *LiveCreditHandler {
	return &LiveCreditHandler{service: service, internalSecret: strings.TrimSpace(internalSecret)}
}

type leaseRequestDTO struct {
	TenantID          string `json:"tenant_id"`
	BusinessSessionID string `json:"business_session_id"`
	RuntimeSessionID  string `json:"runtime_session_id"`
	Generation        string `json:"generation"`
	RequestKey        string `json:"request_key"`
	Final             bool   `json:"final"`
}

type leaseDTO struct {
	LeaseID      string    `json:"lease_id"`
	Sequence     int64     `json:"sequence"`
	GrantedMS    int64     `json:"granted_ms"`
	GrantedUntil time.Time `json:"granted_until"`
	Final        bool      `json:"final"`
}

func (h *LiveCreditHandler) IssueLease(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var in leaseRequestDTO
	if err := decodeJSON(w, r, &in); err != nil {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid lease request.")
		return
	}
	decision, err := h.service.IssueLease(r.Context(), usecase.LeaseRequest{
		Identity: domain.LiveCreditIdentity{TenantID: in.TenantID, BusinessSessionID: in.BusinessSessionID,
			RuntimeSessionID: in.RuntimeSessionID, Generation: in.Generation},
		RequestKey: in.RequestKey, Final: in.Final,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if !decision.Granted {
		response.JSON(w, r, http.StatusOK, map[string]any{"decision": "denied", "reason": decision.Reason, "available_ms": decision.AvailableMS})
		return
	}
	l := decision.Lease
	response.JSON(w, r, http.StatusOK, map[string]any{
		"decision": "granted", "replayed": decision.Replayed, "available_ms": decision.AvailableMS,
		"lease": leaseDTO{LeaseID: l.LeaseID, Sequence: l.Sequence, GrantedMS: l.GrantedMS, GrantedUntil: l.GrantedUntil.UTC(), Final: l.Final},
	})
}

type livenessRequestDTO struct {
	TenantID          string `json:"tenant_id"`
	BusinessSessionID string `json:"business_session_id"`
	RuntimeSessionID  string `json:"runtime_session_id"`
	Generation        string `json:"generation"`
	ObservedAt        string `json:"observed_at"`
}

// RecordLiveness stores a positive liveness observation (P0-FB-020). It has no ledger effect.
func (h *LiveCreditHandler) RecordLiveness(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var in livenessRequestDTO
	if err := decodeJSON(w, r, &in); err != nil {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid liveness request.")
		return
	}
	observedAt, err := time.Parse(time.RFC3339Nano, in.ObservedAt)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid liveness request.")
		return
	}
	err = h.service.RecordLiveness(r.Context(), domain.LiveCreditIdentity{TenantID: in.TenantID, BusinessSessionID: in.BusinessSessionID,
		RuntimeSessionID: in.RuntimeSessionID, Generation: in.Generation}, observedAt)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"recorded": true})
}

type grantRequestDTO struct {
	AvailableAt *time.Time `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	TenantID    string     `json:"tenant_id"`
	AmountMS    int64      `json:"amount_ms"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
	// BasisSource is purchase | admin_grant | test_grant (default test_grant); purchase and
	// admin_grant require BasisRef and a key in their own namespace (order: / admin:).
	BasisSource string `json:"basis_source"`
	BasisRef    string `json:"basis_ref"`
}

// Grant records an auditable test entitlement (H2). The actor and reason are mandatory.
func (h *LiveCreditHandler) Grant(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var in grantRequestDTO
	if err := decodeJSON(w, r, &in); err != nil {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid grant request.")
		return
	}
	balance, replayed, err := h.service.GrantWithBasis(r.Context(), usecase.GrantInput{TenantID: in.TenantID, AmountMS: in.AmountMS,
		Actor: in.ActorID, Reason: in.Reason, Key: in.GrantKey, BasisSource: in.BasisSource, BasisRef: in.BasisRef, AvailableAt: in.AvailableAt, ExpiresAt: in.ExpiresAt})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"balance_ms": balance, "replayed": replayed})
}

type clawbackRequestDTO struct {
	TenantID   string `json:"tenant_id"`
	GrantKey   string `json:"grant_key"`
	RequestKey string `json:"request_key"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
}

// Clawback takes back the unspent minutes of one purchased grant (internal secret). Spent minutes are never reversed; the
// answer says how much was granted and how much was recovered.
func (h *LiveCreditHandler) Clawback(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var in clawbackRequestDTO
	svc, ok := h.service.(interface {
		ClawbackLot(ctx context.Context, tenantID, grantKey, requestKey, actor, reason string) (usecase.ClawbackResult, error)
	})
	if err := decodeJSON(w, r, &in); err != nil || !ok {
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid clawback request.")
		return
	}
	out, err := svc.ClawbackLot(r.Context(), in.TenantID, in.GrantKey, in.RequestKey, in.ActorID, in.Reason)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *LiveCreditHandler) GetSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if tenantID == "" || !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_ACCESS_DENIED", "You do not have access to this workspace.")
		return
	}
	h.writeSummary(w, r, tenantID)
}

// GetTenantSummaryInternal serves the platform administrator's read of one tenant's credit (the
// merchant route needs tenant membership, which a platform-admin credential must not carry). It is
// protected by the internal secret like the lease and grant routes.
func (h *LiveCreditHandler) GetTenantSummaryInternal(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	h.writeSummary(w, r, strings.TrimSpace(chi.URLParam(r, "tenantID")))
}

// GoLiveCheckInternal answers stream-service's pre-publish question: would a first lease be granted for this tenant now.
// Internal secret like the lease routes; it never grants anything.
func (h *LiveCreditHandler) GoLiveCheckInternal(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	check, err := h.service.GoLiveCheck(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{
		"eligible": check.Eligible, "available_ms": check.AvailableMS, "required_ms": check.RequiredMS,
	})
}

func (h *LiveCreditHandler) writeSummary(w http.ResponseWriter, r *http.Request, tenantID string) {
	summary, err := h.service.Summary(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	sessions := make([]map[string]any, 0, len(summary.Sessions))
	for _, s := range summary.Sessions {
		sessions = append(sessions, map[string]any{
			"business_session_id": s.BusinessSessionID, "generation": s.Generation, "billed_ms": s.BilledMS,
			"settled_through": s.SettledThrough, "stop_reason": stopReason(s.StopState), "finalized": s.Finalized,
		})
	}
	out := map[string]any{
		"lots": summary.Lots, "nearest_expires_at": summary.NearestExpiresAt,
		"unit": "ms", "balance_ms": summary.BalanceMS, "granted_ms": summary.GrantedMS, "used_ms": summary.UsedMS,
		"outstanding_lease_ms": summary.OutstandingLease, "sessions": sessions, "last_adjustment": nil,
	}
	if a := summary.LastAdjustment; a != nil {
		out["last_adjustment"] = map[string]any{"reason_code": a.ReasonCode, "direction": a.Direction, "amount_ms": a.AmountMS, "created_at": a.CreatedAt.UTC()}
	}
	response.JSON(w, r, http.StatusOK, out)
}

func stopReason(state string) any {
	if state == "" || state == "none" {
		return nil
	}
	return state
}

func (h *LiveCreditHandler) authorizeInternal(w http.ResponseWriter, r *http.Request) bool {
	if h.internalSecret == "" {
		response.Error(w, r, http.StatusServiceUnavailable, "INTERNAL_AUTH_NOT_CONFIGURED", "Internal service authentication is not configured.")
		return false
	}
	provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(h.internalSecret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "INTERNAL_AUTH_INVALID", "Invalid internal service credentials.")
		return false
	}
	return true
}

func (h *LiveCreditHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usecase.ErrLiveCreditInvalid):
		response.Error(w, r, http.StatusBadRequest, "LIVE_CREDIT_INVALID", "Invalid live minutes request.")
	case errors.Is(err, usecase.ErrLiveCreditStale):
		response.Error(w, r, http.StatusConflict, "stale_generation", "The identity is not the one the API currently binds.")
	case errors.Is(err, usecase.ErrLiveCreditInsufficient):
		response.Error(w, r, http.StatusConflict, "LIVE_CREDIT_INSUFFICIENT", "Not enough live minutes.")
	case errors.Is(err, usecase.ErrTenantLiveSessionActive):
		response.Error(w, r, http.StatusConflict, "TENANT_LIVE_SESSION_ACTIVE", "The tenant has an open live session or unsettled usage.")
	case errors.Is(err, usecase.ErrLiveCreditConflict):
		response.Error(w, r, http.StatusConflict, "LIVE_CREDIT_KEY_CONFLICT", "The key was already used with different content.")
	default:
		response.Error(w, r, http.StatusInternalServerError, "LIVE_CREDIT_INTERNAL_ERROR", "Live minutes request could not be processed.")
	}
}
