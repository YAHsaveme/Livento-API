package httpdelivery

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

// Registers the handlers in the order main.go does and checks that every route under
// /streams/{sessionID}/ reaches its handler. A chi 404 here means another mount swallowed the path;
// a handler reached with nil usecases panics, which is how this test tells the two apart.
func TestSessionScopedRoutesAreReachable(t *testing.T) {
	cfg := config.JWTConfig{Secret: "route-test-secret"}
	lg := slog.Default()
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		NewStreamHandler(nil, cfg).RegisterRoutes(r)
		NewSessionAssetHandler(nil, cfg).RegisterRoutes(r)
		NewStudioMediaHandler(nil, cfg).RegisterRoutes(r)
		NewLiveKitRuntimeHandler(nil, cfg).RegisterRoutes(r)
		NewChatSimulatorHandler(nil, cfg, lg).RegisterRoutes(r)
	})
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		TokenType: "access", UserID: "u", Email: "u@example.test", TenantID: "t", Role: "owner",
	}).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ method, path string }{
		{http.MethodGet, "/assets/"},
		{http.MethodPost, "/assets/"},
		{http.MethodPost, "/assets/bulk"},
		{http.MethodPatch, "/assets/a"},
		{http.MethodDelete, "/assets/a"},
		{http.MethodGet, "/livekit/egress"},
		{http.MethodGet, "/readiness"},
	}
	for _, c := range cases {
		t.Run(c.method+c.path, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/api/v1/workspaces/t/streams/s"+c.path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			reached := false
			func() {
				defer func() {
					if recover() != nil {
						reached = true
					}
				}()
				r.ServeHTTP(w, req)
				reached = w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n"
			}()
			if !reached {
				t.Fatalf("router answered 404 for %s %s", c.method, c.path)
			}
		})
	}
}
