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
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type commentRelayHTTPRepositoryStub struct {
	resolved *domain.ResolvedCommentRelayGrant
}

func (r *commentRelayHTTPRepositoryStub) CreateCommentRelayGrant(_ context.Context, grant domain.CommentRelayGrant, _ string, _ int) (*domain.CommentRelayGrant, error) {
	return &grant, nil
}

func (r *commentRelayHTTPRepositoryStub) ListCommentRelayGrants(context.Context, string, string) ([]domain.CommentRelayGrant, error) {
	return nil, nil
}

func (r *commentRelayHTTPRepositoryStub) RevokeCommentRelayGrant(context.Context, string, string, string, string, time.Time) error {
	return nil
}

func (r *commentRelayHTTPRepositoryStub) ResolveCommentRelayGrant(context.Context, string, time.Time) (*domain.ResolvedCommentRelayGrant, error) {
	return r.resolved, nil
}

type commentRelayHTTPRateLimiter struct{}

func (commentRelayHTTPRateLimiter) Allow(context.Context, string, int, time.Duration) (bool, error) {
	return true, nil
}

type commentRelayHTTPIngestion struct {
	calls int
}

func (i *commentRelayHTTPIngestion) IngestChatMessage(context.Context, domain.ChatMessageRequest) (*domain.IngestionResult, error) {
	i.calls++
	return &domain.IngestionResult{Status: "accepted"}, nil
}

func TestCommentRelayIngestRequiresCapabilityBearer(t *testing.T) {
	router, ingestion := newCommentRelayHTTPRouter(t)
	request := httptest.NewRequest(http.MethodPost, "/comment-relay/messages", strings.NewReader(`{"external_message_id":"m-1","text":"Xin chào"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if ingestion.calls != 0 {
		t.Fatal("comment ingestion ran without a relay capability")
	}
}

func TestCommentRelayIngestRejectsClientSelectedTenant(t *testing.T) {
	router, ingestion := newCommentRelayHTTPRouter(t)
	body := `{"external_message_id":"m-1","text":"Xin chào","tenant_id":"attacker-tenant"}`
	request := httptest.NewRequest(http.MethodPost, "/comment-relay/messages", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer lcr_AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusBadRequest, response.Body.String())
	}
	if ingestion.calls != 0 {
		t.Fatal("comment ingestion accepted a client-selected tenant")
	}
}

func TestCommentRelayManagementRequiresWorkspaceOwnerOrAdmin(t *testing.T) {
	router, _ := newCommentRelayHTTPRouter(t)
	path := "/workspaces/tenant-1/streams/4a21f0ba-9b3f-4b0f-9c0c-9d23c851b42a/comment-relay/grants"
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		TokenType: "access",
		UserID:    "viewer-1",
		TenantID:  "tenant-1",
		Role:      "viewer",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "viewer-1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	signed, err := token.SignedString([]byte(ingestionHandlerTestSecret))
	if err != nil {
		t.Fatalf("sign viewer token: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"label":"OBS"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+signed)
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestCommentRelayCreateReturnsOneTimeCredentialWithNoStore(t *testing.T) {
	router, _ := newCommentRelayHTTPRouter(t)
	path := "/workspaces/tenant-1/streams/4a21f0ba-9b3f-4b0f-9c0c-9d23c851b42a/comment-relay/grants"
	request := authenticatedIngestionRequest(t, http.MethodPost, path, "tenant-1", `{"label":"OBS máy chính","expires_in_minutes":60}`)
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusCreated, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	if !strings.Contains(response.Body.String(), `"token":"lcr_`) {
		t.Fatalf("one-time relay credential missing from create response: %s", response.Body.String())
	}
}

func newCommentRelayHTTPRouter(t *testing.T) (http.Handler, *commentRelayHTTPIngestion) {
	t.Helper()
	repository := &commentRelayHTTPRepositoryStub{resolved: &domain.ResolvedCommentRelayGrant{
		GrantID:   "96bd9054-f925-4831-bdb0-b0b9fa81aebc",
		TenantID:  "tenant-1",
		SessionID: "session-1",
	}}
	ingestion := &commentRelayHTTPIngestion{}
	service, err := usecase.NewCommentRelayService(repository, commentRelayHTTPRateLimiter{}, ingestion, usecase.CommentRelayOptions{})
	if err != nil {
		t.Fatalf("NewCommentRelayService() error = %v", err)
	}
	router := chi.NewRouter()
	NewCommentRelayHandler(service, config.JWTConfig{Secret: ingestionHandlerTestSecret}).RegisterRoutes(router)
	return router, ingestion
}
