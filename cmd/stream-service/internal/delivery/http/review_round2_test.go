package httpdelivery

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

func signedToken(t *testing.T, cfg config.JWTConfig, claims middleware.Claims) string {
	t.Helper()
	claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
	claims.TokenType = "access"
	claims.UserID = "u"
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// Operators run live sessions but cannot edit or finalize them.
func TestOperatorCannotConfigureSessions(t *testing.T) {
	cfg := config.JWTConfig{Secret: "fixture"}
	token := signedToken(t, cfg, middleware.Claims{TenantIDs: []string{"t"}, TenantRoles: map[string]string{"t": "operator"}})
	for _, route := range [][2]string{
		{"POST", "/workspaces/t/streams"}, {"PATCH", "/workspaces/t/streams/s"},
		{"POST", "/workspaces/t/streams/s/duplicate"}, {"PUT", "/workspaces/t/streams/s/cast"},
		{"POST", "/workspaces/t/streams/s/schedule"}, {"POST", "/workspaces/t/streams/s/complete"},
		{"POST", "/workspaces/t/streams/s/cancel"}, {"POST", "/workspaces/t/streams/s/fail"},
	} {
		t.Run(route[0]+" "+route[1], func(t *testing.T) {
			r := chi.NewRouter()
			NewStreamHandler(&operatorUsecase{}, cfg).RegisterRoutes(r)
			req := httptest.NewRequest(route[0], route[1], strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Fatalf("operator reached configuration route: %d", w.Code)
			}
		})
	}
}

// A token with no tenant scope used to skip the tenant check on the event stream.
func TestSSERejectsTokenWithoutTenantScope(t *testing.T) {
	cfg := config.JWTConfig{Secret: "fixture"}
	for name, claims := range map[string]middleware.Claims{
		"no tenants":   {},
		"other tenant": {TenantIDs: []string{"other"}, TenantRoles: map[string]string{"other": "owner"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := chi.NewRouter()
			r.Route("/workspaces/{tenantID}/streams/{sessionID}/events", NewSSEHandler(nil, cfg, nil).RegisterRoutes)
			req := httptest.NewRequest("GET", "/workspaces/t/streams/s/events/", nil)
			req.Header.Set("Authorization", "Bearer "+signedToken(t, cfg, claims))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Fatalf("status=%d", w.Code)
			}
		})
	}
}
