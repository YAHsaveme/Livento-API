package middleware

import (
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequiredAccountVerificationRejectsLegacyUnverifiedAndWrongTerms(t *testing.T) {
	cfg := config.JWTConfig{Secret: "unit-test-key-not-real", RequireTokenType: true, RequireAccountVerification: true}
	for _, tc := range []struct {
		name     string
		verified *bool
		version  string
		want     int
	}{
		{"legacy", nil, "", 403}, {"unverified", new(false), "2026-10-21", 403}, {"old-terms", new(true), "2026-10-20", 403}, {"ready", new(true), "2026-10-21", 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := jwt.MapClaims{"user_id": "user", "token_type": "access", "exp": time.Now().Add(time.Minute).Unix(), "legal_version": tc.version}
			if tc.verified != nil {
				claims["email_verified"] = *tc.verified
			}
			signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.Secret))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/merchant", nil)
			req.Header.Set("Authorization", "Bearer "+signed)
			res := httptest.NewRecorder()
			Auth(cfg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })).ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("status %d want%d", res.Code, tc.want)
			}
		})
	}
}
