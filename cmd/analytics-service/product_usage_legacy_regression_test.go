package main

import (
	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Uses only pre-batch5 symbols, so the same test runs on 932b693 and demonstrates
// the missing route (404) rather than merely failing to compile new types.
func TestProductUsageDisabledRoutesAreExplicit(t *testing.T) {
	r := buildRouter(analyticsconfig.Config{}, fakePinger{}, analyticshttp.NewHandler(nil, 366), nil, nil)
	for _, path := range []string{"/api/v1/analytics/product-usage/consent", "/api/v1/workspaces/22222222-2222-4222-8222-222222222222/analytics/product-usage/events"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: got %d, want explicit disabled 503", path, w.Code)
		}
	}
}
