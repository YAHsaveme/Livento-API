package httpserver

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/pkg/config"
)

func TestMetricsRequiresBearerTokenWhenConfigured(t *testing.T) {
	router := NewBaseRouter(config.HTTPServerConfig{
		AppEnv:             "development",
		WriteTimeout:       2 * time.Second,
		MetricsBearerToken: "metrics-secret",
	}, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-secret")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestMetricsHiddenInProductionWithoutToken(t *testing.T) {
	router := NewBaseRouter(config.HTTPServerConfig{
		AppEnv:       "production",
		WriteTimeout: 2 * time.Second,
	}, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://example.com/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

func TestProductionRouterFailsClosedWithoutSharedRateLimitStore(t *testing.T) {
	router := NewBaseRouter(config.HTTPServerConfig{
		AppEnv:                "production",
		WriteTimeout:          2 * time.Second,
		RateLimitGlobalMinute: 300,
		RateLimitFailClosed:   true,
	}, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	router.Get("/api/test", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://example.com/api/test", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}
