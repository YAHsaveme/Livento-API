package middleware

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkspaceUsesCurrentMembership(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		err        error
		status     int
	}{
		{"removed", "", nil, 403}, {"downgraded", "viewer", nil, 403},
		{"operator", "operator", nil, 204}, {"database unavailable", "", errors.New("offline"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := chi.NewRouter()
			r.Use(withWorkspaceLookup(func(_ context.Context, tenant, user string) (string, error) {
				if tenant != "t1" || user != "u1" {
					t.Fatalf("wrong scope: %s/%s", tenant, user)
				}
				return tc.role, tc.err
			}))
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx := context.WithValue(r.Context(), UserIDKey, "u1")
					ctx = context.WithValue(ctx, TenantIDsKey, []string{"t1"})
					ctx = context.WithValue(ctx, TenantRolesKey, map[string]string{"t1": "admin"})
					next.ServeHTTP(w, r.WithContext(ctx))
				})
			})
			r.Route("/workspaces/{tenantID}", func(r chi.Router) {
				r.Use(WorkspaceContext)
				r.Use(RequireRole("owner", "admin", "operator"))
				r.Post("/stop", func(w http.ResponseWriter, r *http.Request) {
					if GetTenantRole(r.Context()) != tc.role {
						t.Fatal("JWT role still used")
					}
					w.WriteHeader(204)
				})
			})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/workspaces/t1/stop", nil))
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d", w.Code, tc.status)
			}
		})
	}
}
