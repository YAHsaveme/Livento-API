package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
)

func TestRequestIDUsesIncomingHeaderAndStoresContext(t *testing.T) {
	var contextRequestID string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contextRequestID = GetRequestID(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "request-123")
	rec := httptest.NewRecorder()

	RequestID(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if got := rec.Header().Get("X-Request-ID"); got != "request-123" {
		t.Fatalf("response X-Request-ID = %q, want request-123", got)
	}
	if contextRequestID != "request-123" {
		t.Fatalf("context request id = %q, want request-123", contextRequestID)
	}
}

func TestWorkspaceContextSelectsRoleForRouteTenant(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", func(r chi.Router) {
		r.Use(WorkspaceContext)
		r.With(RequireRole("admin")).Get("/", func(w http.ResponseWriter, r *http.Request) {
			if GetTenantID(r.Context()) != "tenant-2" || GetTenantRole(r.Context()) != "admin" {
				t.Fatalf("workspace context tenant=%q role=%q", GetTenantID(r.Context()), GetTenantRole(r.Context()))
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	ctx := context.WithValue(context.Background(), TenantIDsKey, []string{"tenant-1", "tenant-2"})
	ctx = context.WithValue(ctx, TenantRolesKey, map[string]string{"tenant-1": "owner", "tenant-2": "admin"})
	req := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-2/", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestTenantContextAndRequireRole(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := GetTenantID(r.Context()); got != "tenant-1" {
			t.Fatalf("tenant id = %q, want tenant-1", got)
		}
		if got := GetTenantRole(r.Context()); got != "admin" {
			t.Fatalf("tenant role = %q, want admin", got)
		}
		w.WriteHeader(http.StatusAccepted)
	})

	ctx := context.WithValue(context.Background(), TenantIDKey, "tenant-1")
	ctx = context.WithValue(ctx, TenantRoleKey, "admin")
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	TenantContext(RequireRole("owner", "admin")(next)).ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusAccepted)
	}
}

func TestTenantContextRejectsMissingTenantID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	TenantContext(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestRequireRoleRejectsUnauthorizedRole(t *testing.T) {
	ctx := context.WithValue(context.Background(), TenantRoleKey, "viewer")
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	RequireRole("owner")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestAuthAcceptsValidBearerToken(t *testing.T) {
	cfg := config.JWTConfig{Secret: "test-secret", RequireTokenType: true}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		TokenType:        "access",
		UserID:           "user-1",
		Email:            "user@example.com",
		TenantID:         "tenant-1",
		TenantIDs:        []string{"tenant-2", "tenant-1"},
		Role:             "owner",
		Permissions:      []string{"realtime:read:any"},
		TenantRoles:      map[string]string{"tenant-1": "owner", "tenant-2": "admin"},
	})
	tokenString, err := token.SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := GetUserID(r.Context()); got != "user-1" {
			t.Fatalf("user id = %q, want user-1", got)
		}
		if got := GetUserEmail(r.Context()); got != "user@example.com" {
			t.Fatalf("email = %q, want user@example.com", got)
		}
		if got := GetTenantID(r.Context()); got != "tenant-1" {
			t.Fatalf("tenant id = %q, want tenant-1", got)
		}
		if !HasTenant(r.Context(), "tenant-2") {
			t.Fatal("tenant ids should include tenant-2")
		}
		if got := GetTenantRole(r.Context()); got != "owner" {
			t.Fatalf("tenant role = %q, want owner", got)
		}
		if !HasPermission(r.Context(), "realtime:read:any") {
			t.Fatal("permissions should include realtime:read:any")
		}
		w.WriteHeader(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+tokenString)
	rec := httptest.NewRecorder()

	Auth(cfg)(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestAuthRejectsRefreshTokenAsBearer(t *testing.T) {
	cfg := config.JWTConfig{Secret: "test-secret"}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		TokenType:        "refresh",
		UserID:           "user-1",
	})
	tokenString, err := token.SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+tokenString)
	recorder := httptest.NewRecorder()
	Auth(cfg)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("refresh token must not reach the protected handler")
	})).ServeHTTP(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
}

func TestAuthRejectsMissingSigningSecret(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()

	Auth(config.JWTConfig{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

func TestAuthRejectsMissingOrInvalidBearerToken(t *testing.T) {
	tests := []struct {
		name          string
		authorization string
	}{
		{name: "missing"},
		{name: "invalid prefix", authorization: "Token abc"},
		{name: "invalid token", authorization: "Bearer abc"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", tt.authorization)
			rec := httptest.NewRecorder()

			Auth(config.JWTConfig{Secret: "test-secret"})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Fatal("next handler should not be called")
			})).ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
		})
	}
}

func TestRecoveryConvertsPanicToInternalServerError(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	logger := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))

	Recovery(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}
