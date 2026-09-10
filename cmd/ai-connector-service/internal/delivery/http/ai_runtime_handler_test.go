package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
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
