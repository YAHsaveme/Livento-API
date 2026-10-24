package main

import (
	"context"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"github.com/livento/livento/pkg/accountpolicy"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type productRateStore struct {
	allowed  bool
	err      error
	identity string
}

func (s *productRateStore) Take(_ context.Context, identity string, limit int64, _ time.Duration) (pkgmiddleware.RateLimitDecision, error) {
	s.identity = identity
	return pkgmiddleware.RateLimitDecision{Allowed: s.allowed, Limit: limit, RetryAfter: time.Second}, s.err
}
func TestProductUsageRoutesJWTDisabledRateLimitAndMembershipRequired(t *testing.T) {
	t.Setenv("JWT_SECRET", strings.Repeat("j", 32))
	t.Setenv("JWT_ISSUER", "")
	t.Setenv("JWT_AUDIENCE", "")
	t.Setenv("JWT_REQUIRE_ACCOUNT_VERIFICATION", "false")
	claims := pkgmiddleware.Claims{EmailVerified: true, LegalVersion: accountpolicy.CurrentLegalVersion, UserID: "11111111-1111-4111-8111-111111111111", TenantID: "22222222-2222-4222-8222-222222222222", Role: "member", TokenType: "access", RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(strings.Repeat("j", 32)))
	if err != nil {
		t.Fatal(err)
	}
	h := analyticshttp.NewHandler(nil, 366)
	cfg := analyticsconfig.Config{ProductUsageEnabled: true, ProductUsageRateLimitPerMinute: 60}
	store := &productRateStore{allowed: true}
	call := func(c analyticsconfig.Config, path string, auth bool, rate pkgmiddleware.RateLimitStore) int {
		router := buildRouter(c, fakePinger{}, h, nil, rate)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"status":"granted"}`))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	consent := "/api/v1/analytics/product-usage/consent"
	events := "/api/v1/workspaces/22222222-2222-4222-8222-222222222222/analytics/product-usage/events"
	if code := call(cfg, consent, false, store); code != 401 {
		t.Fatalf("jwt=%d", code)
	}
	if code := call(analyticsconfig.Config{}, consent, false, nil); code != 503 {
		t.Fatalf("disabled=%d", code)
	}
	store.allowed = false
	if code := call(cfg, consent, true, store); code != 429 {
		t.Fatalf("limit=%d", code)
	}
	if !strings.Contains(store.identity, claims.UserID) {
		t.Fatal("limiter did not use authenticated identity")
	}
	store.err = errors.New("redis unavailable")
	if code := call(cfg, consent, true, store); code != 503 {
		t.Fatalf("fail closed=%d", code)
	}
	store.err = nil
	store.allowed = true
	if code := call(cfg, events, true, store); code != 503 {
		t.Fatalf("missing membership DB=%d", code)
	}
}
func TestProductUsageConfigurationIsOffAndRequiresDedicatedSalt(t *testing.T) {
	t.Setenv("ANALYTICS_PRODUCT_USAGE_ENABLED", "")
	c := analyticsconfig.Load()
	if c.ProductUsageEnabled {
		t.Fatal("enabled by default")
	}
	c.ProductUsageEnabled = true
	if validateProductUsageConfig(c) == nil {
		t.Fatal("missing salt accepted")
	}
	c.ProductUsageSalt = strings.Repeat("p", 32)
	if err := validateProductUsageConfig(c); err != nil {
		t.Fatal(err)
	}
	c.ProductUsageRetentionDays = 366
	if validateProductUsageConfig(c) == nil {
		t.Fatal("unbounded retention")
	}
	c.ProductUsageRetentionDays = 90
	c.WebTrafficVisitorHashSalt = c.ProductUsageSalt
	if validateProductUsageConfig(c) == nil {
		t.Fatal("shared salt accepted")
	}
}
