package metrics

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/livento/livento/pkg/config"
)

func TestHandlerRequiresBearerToken(t *testing.T) {
	handler := Handler(config.HTTPServerConfig{
		AppEnv:             "production",
		MetricsBearerToken: "metrics-secret",
	})

	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}

	authorized := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-secret")
	handler.ServeHTTP(authorized, req)
	if authorized.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", authorized.Code, http.StatusOK)
	}
}

func TestHandlerIsHiddenInProductionWithoutToken(t *testing.T) {
	handler := Handler(config.HTTPServerConfig{AppEnv: "production"})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}
