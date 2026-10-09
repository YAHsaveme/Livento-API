package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/middleware"
)

func TestAIRuntimeHandlerRegistersDirectorCatalogRoutes(t *testing.T) {
	router := chi.NewRouter()
	NewAIRuntimeHandler(nil, nil).RegisterRoutes(router)

	routes := map[string]bool{}
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes[method+" "+route] = true
		return nil
	}); err != nil {
		t.Fatalf("walk routes: %v", err)
	}

	for _, route := range []string{
		"POST /sessions/{sessionID}/attach",
		"POST /sessions/{sessionID}/plan/create",
		"POST /sessions/{sessionID}/catalog/prepare",
		"POST /sessions/{sessionID}/merchant-preparation",
		"GET /sessions/{sessionID}/merchant-preparation",
		"PUT /sessions/{sessionID}/merchant-preparation/drafts",
		"POST /sessions/{sessionID}/merchant-preparation/submit",
		"POST /sessions/{sessionID}/merchant-preparation/approve",
		"POST /sessions/{sessionID}/merchant-preparation/bind",
		"POST /sessions/{sessionID}/merchant-preparation/generate",
		"GET /sessions/{sessionID}/merchant-preparation/generation",
		"POST /sessions/{sessionID}/merchant-preparation/generation/cancel",
		"POST /sessions/{sessionID}/media/sources",
	} {
		if !routes[route] {
			t.Errorf("route %q is not registered", route)
		}
	}

	request := httptest.NewRequest(http.MethodPost, "/sessions/stream-1/catalog/prepare", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("catalog prepare without owner/admin role returned %d, want 403", recorder.Code)
	}
}

func TestMerchantPreparationOwnerAndAdminPassOperatorBoundary(t *testing.T) {
	for _, role := range []string{"owner", "admin"} {
		t.Run(role, func(t *testing.T) {
			handler := requireAIRuntimeOperator(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, role)
			request := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("%s role returned %d, want %d", role, recorder.Code, http.StatusNoContent)
			}
		})
	}
}

func TestMerchantPreparationRejectsNonOperatorAtBoundary(t *testing.T) {
	for _, role := range []string{"", "viewer", "operator", "member"} {
		t.Run(role, func(t *testing.T) {
			handler := requireAIRuntimeOperator(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, role)
			request := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("%q role returned %d, want %d", role, recorder.Code, http.StatusForbidden)
			}
		})
	}
}

func TestAIRuntimeOperatorMediaRouteUsesDedicatedSecret(t *testing.T) {
	router := chi.NewRouter()
	NewAIRuntimeOperatorHandler(nil, nil, "operator-secret", "media-secret").RegisterRoutes(router)

	request := httptest.NewRequest(http.MethodGet, "/sessions/tenant-1/stream-1/media-sources", nil)
	request.Header.Set("X-Livento-Internal-Secret", "operator-secret")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("operator secret on media route returned %d, want 401", recorder.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/sessions/tenant-1/stream-1/media-sources", nil)
	request.Header.Set("X-Livento-Internal-Secret", "media-secret")
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("media secret did not pass route authorization: status %d", recorder.Code)
	}
}
