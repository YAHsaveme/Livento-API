package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type noConnections struct{}

func (noConnections) ListConnections(context.Context, string, string) ([]*domain.PlatformConnection, error) {
	return nil, nil
}

// The catalog and readiness routes must stay reachable next to the OAuth route family
// /workspaces/{tenantID}/platforms/{platform}, which would otherwise swallow them with a 404
// (found on the first real Studio load of the 023 dev environment).
func TestIntegrationRoutesAreNotShadowedByOAuthPlatformRoutes(t *testing.T) {
	cfg := config.JWTConfig{Secret: "integration-routes-test-secret"}
	service := usecase.NewPlatformIntegrationService(noConnections{}, nil, nil)
	noop := func(http.ResponseWriter, *http.Request) {}

	router := chi.NewRouter()
	// Same registration order as cmd/platform-connector-service/main.go.
	router.Route("/workspaces/{tenantID}/platforms/tiktok", func(r chi.Router) { r.Get("/connections", noop) })
	NewPlatformOAuthHandler(nil, cfg).RegisterRoutes(router)
	NewPlatformIntegrationHandler(service, cfg).RegisterRoutes(router)
	router.Get("/workspaces/{tenantID}/platforms/broadcast-destinations", noop)
	router.Get("/workspaces/{tenantID}/platforms/sessions/{sessionID}/comment-readiness", noop)
	router.Route("/workspaces/{tenantID}/platforms/facebook/sessions/{sessionID}/live", func(r chi.Router) { r.Get("/", noop) })

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		TokenType: "access", UserID: "owner-1", TenantID: "tenant-1", Role: "owner",
		RegisteredClaims: jwt.RegisteredClaims{Subject: "owner-1", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	}).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/workspaces/tenant-1/platforms/catalog",
		"/workspaces/tenant-1/platforms/facebook/integration-readiness",
		"/workspaces/tenant-1/platforms/youtube/integration-readiness",
		"/workspaces/tenant-1/platforms/tiktok/integration-readiness",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200; body = %q", path, response.Code, response.Body.String())
		}
	}
}
