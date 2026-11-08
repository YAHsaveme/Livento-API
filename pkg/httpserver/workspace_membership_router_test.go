package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

// Builds the router the way customer-service and moderation-service do: the membership middleware goes
// through the base-router constructor (a later Use would panic because /metrics is already registered).
func TestBaseRouterLiveMembership(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		err        error
		want       int
	}{
		{"member", "admin", nil, 204}, {"removed", "", nil, 403}, {"database error fails closed", "", errors.New("down"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := middleware.WorkspaceLookupFunc(func(context.Context, string, string) (string, error) { return tc.role, tc.err })
			r := NewBaseRouterWithRateLimitStore(config.HTTPServerConfig{AppEnv: "development", WriteTimeout: 2 * time.Second},
				slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), nil, lookup)
			r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
			r.Post("/internal/v1/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
			r.Route("/api/v1/workspaces/{tenantID}/billing", func(r chi.Router) {
				r.Use(func(next http.Handler) http.Handler { // stands in for Auth
					return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
						ctx := context.WithValue(q.Context(), middleware.UserIDKey, "u1")
						ctx = context.WithValue(ctx, middleware.TenantIDsKey, []string{"t1"})
						ctx = context.WithValue(ctx, middleware.TenantRolesKey, map[string]string{"t1": "admin"})
						next.ServeHTTP(w, q.WithContext(ctx))
					})
				})
				r.Use(middleware.WorkspaceContext)
				r.Get("/orders", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
			})
			for path, method := range map[string]string{"/healthz": "GET", "/internal/v1/x": "POST", "/metrics": "GET"} {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
				if w.Code != 200 {
					t.Fatalf("%s = %d, must not depend on membership", path, w.Code)
				}
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/workspaces/t1/billing/orders", nil))
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d", w.Code, tc.want)
			}
		})
	}
}
