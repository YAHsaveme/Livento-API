package httpdelivery

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

// The body-tenant aliases must apply the same tenant and role gate as the
// workspace routes, before the usecase (nil here) is ever reached.
func TestTikTokBodyTenantAliasRejectsOutsiders(t *testing.T) {
	cfg := config.JWTConfig{Secret: "fixture"}
	for name, claims := range map[string]middleware.Claims{
		"no tenant scope": {},
		"other tenant":    {TenantIDs: []string{"x"}, TenantRoles: map[string]string{"x": "owner"}},
		"viewer":          {TenantIDs: []string{"t"}, TenantRoles: map[string]string{"t": "viewer"}},
	} {
		for path, body := range map[string]string{"/tiktok/oauth/authorize": `{"tenant_id":"t"}`, "/tiktok/oauth/token": `{"tenant_id":"t","code":"c"}`} {
			t.Run(name+path, func(t *testing.T) {
				claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
				claims.TokenType, claims.UserID = "access", "u"
				token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.Secret))
				if err != nil {
					t.Fatal(err)
				}
				r := chi.NewRouter()
				NewTikTokHandler(nil, cfg).RegisterRoutes(r)
				req := httptest.NewRequest("POST", path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				if w.Code != 403 {
					t.Fatalf("status=%d body=%s", w.Code, w.Body)
				}
			})
		}
	}
}
