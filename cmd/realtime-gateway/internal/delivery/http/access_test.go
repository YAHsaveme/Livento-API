package httpdelivery

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	pkgconfig "github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

func TestAccessValidatorStrictAllowsClaimTenant(t *testing.T) {
	req := requestWithIdentity("user-1", []string{"tenant-1"}, nil)
	validator := NewAccessValidator(AccessValidatorOptions{Mode: "strict"})

	if err := validator.ValidateSSEAccess(req, "tenant-1"); err != nil {
		t.Fatalf("ValidateSSEAccess() error = %v", err)
	}
}

func TestAccessValidatorStrictRejectsMissingTenantScope(t *testing.T) {
	req := requestWithIdentity("user-1", nil, nil)
	validator := NewAccessValidator(AccessValidatorOptions{Mode: "strict"})

	err := validator.ValidateSSEAccess(req, "tenant-1")
	if accessErr, ok := err.(*AccessError); !ok || accessErr.Status != http.StatusForbidden || accessErr.Code != "TENANT_SCOPE_REQUIRED" {
		t.Fatalf("error = %#v, want TENANT_SCOPE_REQUIRED forbidden", err)
	}
}

func TestAccessValidatorRejectsHeaderMismatch(t *testing.T) {
	req := requestWithIdentity("user-1", []string{"tenant-1"}, nil)
	req.Header.Set("X-Tenant-ID", "tenant-2")
	validator := NewAccessValidator(AccessValidatorOptions{Mode: "strict"})

	err := validator.ValidateSSEAccess(req, "tenant-1")
	if accessErr, ok := err.(*AccessError); !ok || accessErr.Status != http.StatusForbidden || accessErr.Code != "TENANT_MISMATCH" {
		t.Fatalf("error = %#v, want TENANT_MISMATCH forbidden", err)
	}
}

func TestAccessValidatorJWTOrHeaderAllowsHeaderFallback(t *testing.T) {
	req := requestWithIdentity("user-1", nil, nil)
	req.Header.Set("X-Tenant-ID", "tenant-1")
	validator := NewAccessValidator(AccessValidatorOptions{Mode: "jwt_or_header"})

	if err := validator.ValidateSSEAccess(req, "tenant-1"); err != nil {
		t.Fatalf("ValidateSSEAccess() error = %v", err)
	}
}

func TestAccessValidatorUsesTenantAccessStoreWhenTokenHasNoTenantClaim(t *testing.T) {
	req := requestWithIdentity("user-1", nil, nil)
	validator := NewAccessValidator(AccessValidatorOptions{
		Mode:              "strict",
		TenantAccessStore: fakeTenantAccessStore{allowed: true},
	})

	if err := validator.ValidateSSEAccess(req, "tenant-1"); err != nil {
		t.Fatalf("ValidateSSEAccess() error = %v", err)
	}
}

func TestAccessValidatorRejectsTenantAccessStoreDenied(t *testing.T) {
	req := requestWithIdentity("user-1", nil, nil)
	validator := NewAccessValidator(AccessValidatorOptions{
		Mode:              "strict",
		TenantAccessStore: fakeTenantAccessStore{allowed: false},
	})

	err := validator.ValidateSSEAccess(req, "tenant-1")
	if accessErr, ok := err.(*AccessError); !ok || accessErr.Status != http.StatusForbidden || accessErr.Code != "TENANT_FORBIDDEN" {
		t.Fatalf("error = %#v, want TENANT_FORBIDDEN forbidden", err)
	}
}

func TestAccessValidatorDoesNotUseStoreToOverrideExplicitTenantClaim(t *testing.T) {
	req := requestWithIdentity("user-1", []string{"tenant-2"}, nil)
	validator := NewAccessValidator(AccessValidatorOptions{
		Mode:              "strict",
		TenantAccessStore: fakeTenantAccessStore{allowed: true},
	})

	err := validator.ValidateSSEAccess(req, "tenant-1")
	if accessErr, ok := err.(*AccessError); !ok || accessErr.Status != http.StatusForbidden || accessErr.Code != "TENANT_FORBIDDEN" {
		t.Fatalf("error = %#v, want TENANT_FORBIDDEN forbidden", err)
	}
}

func TestAccessValidatorReturnsUnavailableWhenTenantStoreFails(t *testing.T) {
	req := requestWithIdentity("user-1", nil, nil)
	validator := NewAccessValidator(AccessValidatorOptions{
		Mode:              "strict",
		TenantAccessStore: fakeTenantAccessStore{err: errors.New("database down")},
	})

	err := validator.ValidateSSEAccess(req, "tenant-1")
	if accessErr, ok := err.(*AccessError); !ok || accessErr.Status != http.StatusServiceUnavailable || accessErr.Code != "TENANT_VALIDATION_UNAVAILABLE" {
		t.Fatalf("error = %#v, want TENANT_VALIDATION_UNAVAILABLE service unavailable", err)
	}
}

func TestAccessValidatorAllowsExplicitRealtimeAdminPermission(t *testing.T) {
	req := requestWithIdentity("user-1", nil, []string{"realtime:read:any"})
	validator := NewAccessValidator(AccessValidatorOptions{Mode: "strict"})

	if err := validator.ValidateSSEAccess(req, "tenant-1"); err != nil {
		t.Fatalf("ValidateSSEAccess() error = %v", err)
	}
}

type fakeTenantAccessStore struct {
	allowed bool
	err     error
}

func (s fakeTenantAccessStore) UserHasTenantAccess(context.Context, string, string) (bool, error) {
	return s.allowed, s.err
}

func TestAuthMiddlewareAcceptsCookieToken(t *testing.T) {
	cfg := pkgconfig.JWTConfig{Secret: "secret"}
	token := signAccessToken(t, cfg, middleware.Claims{
		UserID:   "user-1",
		TenantID: "tenant-1",
	})
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	req.AddCookie(&http.Cookie{Name: "livento_access_token", Value: token})
	rec := httptest.NewRecorder()

	AuthMiddleware(cfg, AuthMiddlewareOptions{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := middleware.GetUserID(r.Context()); got != "user-1" {
			t.Fatalf("user id = %q, want user-1", got)
		}
		if !middleware.HasTenant(r.Context(), "tenant-1") {
			t.Fatal("token tenant scope was not stored")
		}
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestAuthMiddlewareRejectsQueryTokenWhenDisabled(t *testing.T) {
	cfg := pkgconfig.JWTConfig{Secret: "secret"}
	token := signAccessToken(t, cfg, middleware.Claims{UserID: "user-1"})
	req := httptest.NewRequest(http.MethodGet, "/events?access_token="+token, nil)
	rec := httptest.NewRecorder()

	AuthMiddleware(cfg, AuthMiddlewareOptions{AllowQueryToken: false})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestAuthMiddlewareAcceptsQueryTokenWhenEnabled(t *testing.T) {
	cfg := pkgconfig.JWTConfig{Secret: "secret"}
	token := signAccessToken(t, cfg, middleware.Claims{UserID: "user-1"})
	req := httptest.NewRequest(http.MethodGet, "/events?access_token="+token, nil)
	rec := httptest.NewRecorder()

	AuthMiddleware(cfg, AuthMiddlewareOptions{AllowQueryToken: true})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := middleware.GetUserID(r.Context()); got != "user-1" {
			t.Fatalf("user id = %q, want user-1", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func requestWithIdentity(userID string, tenantIDs, permissions []string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, userID)
	if len(tenantIDs) > 0 {
		ctx = context.WithValue(ctx, middleware.TenantIDsKey, tenantIDs)
		ctx = context.WithValue(ctx, middleware.TenantIDKey, tenantIDs[0])
	}
	if len(permissions) > 0 {
		ctx = context.WithValue(ctx, middleware.PermissionsKey, permissions)
	}
	return req.WithContext(ctx)
}

func signAccessToken(t *testing.T, cfg pkgconfig.JWTConfig, claims middleware.Claims) string {
	t.Helper()
	claims.RegisteredClaims = jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	tokenString, err := token.SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return tokenString
}
