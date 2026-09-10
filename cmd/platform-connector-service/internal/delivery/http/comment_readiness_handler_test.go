package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
)

type commentReadinessHTTPRepository struct{}

func (commentReadinessHTTPRepository) GetSessionCommentReadiness(_ context.Context, tenantID, sessionID string, now time.Time) (*domain.SessionCommentReadiness, error) {
	return &domain.SessionCommentReadiness{
		TenantID: tenantID, SessionID: sessionID, Platform: domain.PlatformTwitch,
		AccountConnected: true, SessionLinked: true, SourceMode: domain.CommentSourceProviderAPI,
		State: domain.CommentReadinessReady, RealtimeCommentsEntitled: true, UpdatedAt: now,
	}, nil
}

func TestCommentReadinessRequiresAuthentication(t *testing.T) {
	router := newCommentReadinessHTTPRouter()
	request := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/platforms/sessions/session-1/comment-readiness", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestCommentReadinessReturnsServerDerivedSessionState(t *testing.T) {
	router := newCommentReadinessHTTPRouter()
	path := "/workspaces/tenant-1/platforms/sessions/session-1/comment-readiness"
	request := authenticatedIngestionRequest(t, http.MethodGet, path, "tenant-1", "")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusOK, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", response.Header().Get("Cache-Control"))
	}
	for _, expected := range []string{`"session_id":"session-1"`, `"source_mode":"provider_api"`, `"state":"ready"`} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("response missing %s: %s", expected, response.Body.String())
		}
	}
}

func newCommentReadinessHTTPRouter() http.Handler {
	service := usecase.NewSessionCommentReadinessService(commentReadinessHTTPRepository{}, nil)
	router := chi.NewRouter()
	NewSessionCommentReadinessHandler(service, config.JWTConfig{Secret: ingestionHandlerTestSecret}).RegisterRoutes(router)
	return router
}
