package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

const platformAdapterTestSecret = "platform-adapter-test-secret"

type platformAdapterRouterStub struct {
	called bool
	req    domain.PlatformLivestreamRouteRequest
}

func (s *platformAdapterRouterStub) RouteLivestreamEvent(_ context.Context, req domain.PlatformLivestreamRouteRequest) (*domain.PlatformLivestreamRouteResult, error) {
	s.called = true
	s.req = req
	return &domain.PlatformLivestreamRouteResult{Status: "accepted", Platform: req.Platform}, nil
}

func TestPlatformAdapterHandlerRequiresJWT(t *testing.T) {
	stub := &platformAdapterRouterStub{}
	router := newPlatformAdapterHTTPRouter(stub)
	request := httptest.NewRequest(http.MethodPost, "/platforms/tiktok/livestream/events", strings.NewReader(validPlatformAdapterBody("tenant-1", "shopee")))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if stub.called {
		t.Fatal("router was called without authentication")
	}
}

func TestPlatformAdapterHandlerRejectsCrossTenantRequest(t *testing.T) {
	stub := &platformAdapterRouterStub{}
	router := newPlatformAdapterHTTPRouter(stub)
	request := authenticatedPlatformAdapterRequest(t, "tenant-2", "tenant-1", "shopee")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
	if stub.called {
		t.Fatal("router was called for a tenant outside the token claims")
	}
}

func TestPlatformAdapterHandlerUsesAuthenticatedTenantAndPathPlatform(t *testing.T) {
	stub := &platformAdapterRouterStub{}
	router := newPlatformAdapterHTTPRouter(stub)
	request := authenticatedPlatformAdapterRequest(t, "tenant-1", "tenant-1", "shopee")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
	}
	if !stub.called {
		t.Fatal("router was not called")
	}
	if stub.req.TenantID != "tenant-1" {
		t.Fatalf("tenant = %q, want tenant-1", stub.req.TenantID)
	}
	if stub.req.Platform != domain.PlatformTikTok {
		t.Fatalf("platform = %q, want URL platform %q", stub.req.Platform, domain.PlatformTikTok)
	}
}

func newPlatformAdapterHTTPRouter(stub PlatformAdapterRouterUsecase) http.Handler {
	router := chi.NewRouter()
	NewPlatformAdapterHandler(router, stub, config.JWTConfig{Secret: platformAdapterTestSecret})
	return router
}

func authenticatedPlatformAdapterRequest(t *testing.T, tokenTenant, bodyTenant, bodyPlatform string) *http.Request {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		TokenType: "access",
		UserID:    "platform-adapter-test-user",
		TenantID:  tokenTenant,
		Role:      "owner",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "platform-adapter-test-user",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	signed, err := token.SignedString([]byte(platformAdapterTestSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/platforms/tiktok/livestream/events", strings.NewReader(validPlatformAdapterBody(bodyTenant, bodyPlatform)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+signed)
	return request
}

func validPlatformAdapterBody(tenantID, platform string) string {
	return `{"tenant_id":"` + tenantID + `","session_id":"session-1","platform":"` + platform + `","payload":{"event":"chat","text":"Xin chào"}}`
}
