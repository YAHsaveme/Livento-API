package httpdelivery

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func internalRouter(secret string) http.Handler {
	r := chi.NewRouter()
	r.Route("/internal/v1", NewFacebookLiveInternalHandler(nil, secret).RegisterRoutes)
	return r
}

func TestFacebookLiveInternalRoutesRequireTheBearerSecret(t *testing.T) {
	paths := []struct{ method, path string }{
		{http.MethodGet, "/internal/v1/facebook-live/sessions/t/s/live-binding"},
		{http.MethodGet, "/internal/v1/facebook-live/sessions/t/s/live-health"},
		{http.MethodPost, "/internal/v1/facebook-live/sessions/t/s/live-publish"},
		{http.MethodPost, "/internal/v1/facebook-live/sessions/t/s/live-end"},
	}
	for _, p := range paths {
		for name, header := range map[string]string{"missing": "", "wrong": "Bearer nope", "owner jwt shaped": "Bearer eyJhbGciOi.x.y"} {
			req := httptest.NewRequest(p.method, p.path, nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			internalRouter("internal-secret").ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s) = %d", p.method, p.path, name, rec.Code)
			}
		}
		// Unconfigured secret disables the route instead of opening it.
		rec := httptest.NewRecorder()
		internalRouter("").ServeHTTP(rec, httptest.NewRequest(p.method, p.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s unconfigured = %d", p.path, rec.Code)
		}
		// Authorized but the lifecycle is not configured: unavailable, never a panic.
		req := httptest.NewRequest(p.method, p.path, nil)
		req.Header.Set("Authorization", "Bearer internal-secret")
		rec = httptest.NewRecorder()
		internalRouter("internal-secret").ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "rtmp") {
			t.Errorf("%s no service = %d %s", p.path, rec.Code, rec.Body)
		}
	}
}
