package httpdelivery

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/config"
)

func TestPlatformOAuthRoutesCoexistWithDedicatedTikTokRoutes(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/platforms/tiktok", func(r chi.Router) {
		r.Post("/oauth/authorize", func(http.ResponseWriter, *http.Request) {})
		r.Get("/connections", func(http.ResponseWriter, *http.Request) {})
	})
	NewPlatformOAuthHandler(nil, config.JWTConfig{}).RegisterRoutes(router)

	for _, route := range []string{
		"/workspaces/tenant-1/platforms/tiktok/oauth/authorize",
		"/workspaces/tenant-1/platforms/youtube/oauth/authorize",
		"/workspaces/tenant-1/platforms/tiktok_shop/connections/connection-1/refresh",
	} {
		request, err := http.NewRequest(http.MethodOptions, route, nil)
		if err != nil {
			t.Fatal(err)
		}
		if match := chi.NewRouteContext(); !router.Match(match, http.MethodPost, request.URL.Path) && !router.Match(match, http.MethodGet, request.URL.Path) {
			t.Fatalf("route %q was not registered", route)
		}
	}
}
