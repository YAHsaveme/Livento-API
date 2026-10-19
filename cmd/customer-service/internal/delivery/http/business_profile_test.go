package httpdelivery

import (
	"context"
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A missing owner command must not masquerade as an available Admin control.
func TestTask3ProfileOwnerRequiresDedicatedAdminSession(t *testing.T) {
	r := chi.NewRouter()
	NewHandler(nil, config.JWTConfig{}).RegisterRoutes(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/internal/v1/admin/workspaces/cccccccc-cccc-4ccc-8ccc-cccccccccccc/business-profile", nil))
	if w.Code != 401 {
		t.Fatalf("owning profile command must authenticate before data access: got %d, want 401", w.Code)
	}
}

type profileInternalProbe struct {
	domain.Repository
	sessions, mutations int
}

func (p *profileInternalProbe) AdminSession(context.Context, string, string, time.Time) (bool, error) {
	p.sessions++
	return true, nil
}
func (p *profileInternalProbe) BusinessProfile(context.Context, string) (domain.BusinessProfile, error) {
	return domain.UnknownBusinessProfile(), nil
}
func (p *profileInternalProbe) ChangeBusinessProfile(context.Context, admincommand.Actor, string, string, domain.BusinessProfileChange) (json.RawMessage, error) {
	p.mutations++
	return json.RawMessage(`{"version":1}`), nil
}

func TestTask3ReviewProfileInternalSecretBeforeOperatorAndData(t *testing.T) {
	secret := strings.Repeat("i", 40)
	t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", secret)
	jwtSecret := strings.Repeat("a", 40)
	id, jti := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	t.Setenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET", jwtSecret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS", id)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS", id)
	now := time.Now().UTC().Truncate(time.Second)
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id, ID: jti, Issuer: "livento-platform-admin", Audience: jwt.ClaimStrings{"livento-platform-admin-api"}, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}, UserID: id, Role: "platform_admin", TokenType: "platform_admin"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwtSecret))
	if err != nil {
		t.Fatal(err)
	}
	for _, provided := range []string{"", "wrong", secret} {
		p := &profileInternalProbe{}
		router := chi.NewRouter()
		u := usecase.NewCustomerUsecase(p, nil, nil, nil, usecase.Config{})
		NewHandler(u, config.JWTConfig{}, secret).RegisterRoutes(router)
		r := httptest.NewRequest("POST", "/internal/v1/admin/workspaces/cccccccc-cccc-4ccc-8ccc-cccccccccccc/business-profile", strings.NewReader(`{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","expected_version":0,"purpose":"classification_review"}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", jti)
		r.Header.Set("X-Livento-Internal-Secret", provided)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if provided == secret {
			if w.Code != 200 || p.sessions != 1 || p.mutations != 1 {
				t.Fatalf("valid owner request: status=%d sessions=%d mutations=%d", w.Code, p.sessions, p.mutations)
			}
		} else if w.Code != 401 || p.sessions != 0 || p.mutations != 0 {
			t.Errorf("untrusted internal request reached operator/data: status=%d sessions=%d mutations=%d", w.Code, p.sessions, p.mutations)
		}
	}
}
