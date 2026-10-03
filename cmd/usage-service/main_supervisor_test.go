package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	usageconfig "github.com/livento/livento/cmd/usage-service/internal/config"
	usagehttp "github.com/livento/livento/cmd/usage-service/internal/delivery/http"
)

// P0-FB-020: the liveness route exists only when the supervisor flag is on.
func TestLivenessRouteIsNotMountedWithoutTheSupervisorFlag(t *testing.T) {
	post := func(enabled bool) int {
		cfg := usageconfig.Load()
		cfg.FailureSupervisorEnabled = enabled
		router := buildRouter(cfg, nil, nil, usagehttp.NewLiveCreditHandler(nil, "s3cret"))
		req := httptest.NewRequest(http.MethodPost, "/internal/v1/live-credits/liveness", strings.NewReader("{}"))
		req.Header.Set("X-Livento-Internal-Secret", "wrong")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := post(false); got != http.StatusNotFound && got != http.StatusMethodNotAllowed {
		t.Fatalf("disabled: the route must not exist, got %d", got)
	}
	if got := post(true); got != http.StatusUnauthorized {
		t.Fatalf("enabled: the route must exist and authenticate, got %d", got)
	}
}
