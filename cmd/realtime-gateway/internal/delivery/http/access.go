package httpdelivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/pkg/middleware"
)

type TenantValidationMode string

const (
	TenantValidationStrict      TenantValidationMode = "strict"
	TenantValidationJWTOrHeader TenantValidationMode = "jwt_or_header"
	TenantValidationDisabled    TenantValidationMode = "disabled"
)

type AccessValidatorOptions struct {
	Mode                string
	TenantAccessStore   TenantAccessStore
	TenantLookupTimeout time.Duration
	Logger              *slog.Logger
}

type AccessValidator struct {
	mode                TenantValidationMode
	tenantAccessStore   TenantAccessStore
	tenantLookupTimeout time.Duration
	logger              *slog.Logger
}

type TenantAccessStore interface {
	UserHasTenantAccess(ctx context.Context, userID, tenantID string) (bool, error)
}

type AccessError struct {
	Status  int
	Code    string
	Message string
}

func (e *AccessError) Error() string {
	return e.Message
}

func NewAccessValidator(opts AccessValidatorOptions) *AccessValidator {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &AccessValidator{
		mode:                normalizeTenantValidationMode(opts.Mode),
		tenantAccessStore:   opts.TenantAccessStore,
		tenantLookupTimeout: normalizeTenantLookupTimeout(opts.TenantLookupTimeout),
		logger:              logger,
	}
}

func (v *AccessValidator) ValidateSSEAccess(r *http.Request, routeTenantID string) error {
	routeTenantID = strings.TrimSpace(routeTenantID)
	if routeTenantID == "" {
		return newAccessError(http.StatusBadRequest, "MISSING_TENANT", "tenant id is required")
	}
	if v == nil || v.mode == TenantValidationDisabled {
		return nil
	}

	userID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if userID == "" {
		return newAccessError(http.StatusUnauthorized, "UNAUTHORIZED", "missing authenticated user")
	}

	headerTenantID := firstNonEmpty(
		r.Header.Get("X-Tenant-ID"),
		r.Header.Get("X-Workspace-ID"),
	)
	if headerTenantID != "" && headerTenantID != routeTenantID {
		v.logger.Warn("SSE tenant header mismatch",
			"user_id", userID,
			"route_tenant_id", routeTenantID,
			"header_tenant_id", headerTenantID,
		)
		return newAccessError(http.StatusForbidden, "TENANT_MISMATCH", "tenant header does not match route tenant")
	}

	if middleware.HasPermission(r.Context(), "realtime:read:any", "tenant:read:any", "livento:admin") {
		return nil
	}

	allowedTenants := middleware.GetTenantIDs(r.Context())
	if len(allowedTenants) > 0 {
		if middleware.HasTenant(r.Context(), routeTenantID) {
			return nil
		}
		v.logger.Warn("SSE tenant claim mismatch",
			"user_id", userID,
			"route_tenant_id", routeTenantID,
			"allowed_tenant_ids", allowedTenants,
		)
		return newAccessError(http.StatusForbidden, "TENANT_FORBIDDEN", "token is not allowed to access this tenant")
	}

	if v.tenantAccessStore != nil {
		lookupCtx, cancel := context.WithTimeout(r.Context(), v.tenantLookupTimeout)
		defer cancel()

		allowed, err := v.tenantAccessStore.UserHasTenantAccess(lookupCtx, userID, routeTenantID)
		if err != nil {
			v.logger.Error("SSE tenant membership lookup failed",
				"user_id", userID,
				"tenant_id", routeTenantID,
				"error", err,
			)
			return newAccessError(http.StatusServiceUnavailable, "TENANT_VALIDATION_UNAVAILABLE", "tenant validation is temporarily unavailable")
		}
		if allowed {
			return nil
		}
		v.logger.Warn("SSE tenant membership denied",
			"user_id", userID,
			"tenant_id", routeTenantID,
		)
		return newAccessError(http.StatusForbidden, "TENANT_FORBIDDEN", "user is not a member of this tenant")
	}

	if v.mode == TenantValidationJWTOrHeader && headerTenantID == routeTenantID {
		v.logger.Warn("SSE tenant validated by trusted header fallback",
			"user_id", userID,
			"tenant_id", routeTenantID,
		)
		return nil
	}

	return newAccessError(http.StatusForbidden, "TENANT_SCOPE_REQUIRED", "token must include tenant_id or tenant_ids for this SSE subscription")
}

func newAccessError(status int, code, message string) *AccessError {
	return &AccessError{Status: status, Code: code, Message: message}
}

func normalizeTenantValidationMode(raw string) TenantValidationMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "strict", "jwt", "claims", "claim":
		return TenantValidationStrict
	case "jwt_or_header", "claim_or_header", "header_fallback":
		return TenantValidationJWTOrHeader
	case "disabled", "off", "none":
		return TenantValidationDisabled
	default:
		return TenantValidationStrict
	}
}

func normalizeTenantLookupTimeout(value time.Duration) time.Duration {
	if value <= 0 {
		return 2 * time.Second
	}
	return value
}

func (m TenantValidationMode) String() string {
	return string(m)
}

func (e *AccessError) ResponseMessage() string {
	if strings.TrimSpace(e.Message) == "" {
		return fmt.Sprintf("SSE access denied: %s", e.Code)
	}
	return e.Message
}
