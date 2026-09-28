package httpdelivery

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/config"
)

func TestFacebookLiveLifecycleRoutesRegisterExactCanonicalPaths(t *testing.T) {
	router := chi.NewRouter()
	NewFacebookLiveLifecycleHandler(nil, config.JWTConfig{Secret: ingestionHandlerTestSecret}).RegisterRoutes(router)

	for method, path := range map[string]string{
		http.MethodGet:  "/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding",
		http.MethodPost: "/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding/end",
	} {
		request, err := http.NewRequest(method, path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if match := chi.NewRouteContext(); !router.Match(match, method, request.URL.Path) {
			t.Fatalf("route %s %q was not registered", method, path)
		}
	}

	for _, path := range []string{
		"/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding",
		"/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding/publish",
		"/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding/end",
	} {
		if match := chi.NewRouteContext(); !router.Match(match, http.MethodPost, path) {
			t.Fatalf("POST route %q was not registered", path)
		}
	}
}

func TestFacebookLiveLifecycleRoutesRequireAuthenticationBeforeReadingCallerSelectors(t *testing.T) {
	router := chi.NewRouter()
	NewFacebookLiveLifecycleHandler(nil, config.JWTConfig{Secret: ingestionHandlerTestSecret}).RegisterRoutes(router)

	request := httptest.NewRequest(http.MethodPost, "/workspaces/tenant-1/platforms/facebook/sessions/session-1/live/binding", strings.NewReader(`{"platform_connection_id":"caller-controlled","page_id":"caller-controlled","existing_live_id":"caller-controlled"}`))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}
