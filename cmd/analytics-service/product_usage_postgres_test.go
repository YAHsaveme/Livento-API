package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/repository"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	"github.com/livento/livento/pkg/accountpolicy"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

type productHTTPEventSink struct{ writes int }

func (s *productHTTPEventSink) WriteProductUsage(context.Context, []domain.ProductUsageEvent) error {
	s.writes++
	return nil
}
func (s *productHTTPEventSink) ProductUsageReport(context.Context, domain.TimeRange, time.Time) (domain.ProductUsageStats, error) {
	return domain.ProductUsageStats{}, nil
}
func TestProductUsageHTTPPostgres(t *testing.T) {
	dsn := os.Getenv("LIVENTO_PRODUCT_USAGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("dedicated migrated PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user, tenant := uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1::uuid,$1::text||'@invalid.test','test')`, user)
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, user)
	}()
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'product test',$1::text,$2)`, tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'member')`, tenant, user)
	secret := strings.Repeat("j", 32)
	t.Setenv("JWT_SECRET", secret)
	t.Setenv("JWT_ISSUER", "test-product")
	t.Setenv("JWT_AUDIENCE", "test-product")
	claims := pkgmiddleware.Claims{UserID: user, TenantID: tenant, Role: "member", TokenType: "access", EmailVerified: true, LegalVersion: accountpolicy.CurrentLegalVersion, RegisteredClaims: jwt.RegisteredClaims{Issuer: "test-product", Audience: jwt.ClaimStrings{"test-product"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	sink := &productHTTPEventSink{}
	service := usecase.NewProductUsageService(repository.NewProductConsentRepository(pool), sink, strings.Repeat("s", 32), 90)
	h := analyticshttp.NewHandler(nil, 366, analyticshttp.WithProductUsageService(service))
	r := buildRouter(analyticsconfig.Config{ProductUsageEnabled: true, ProductUsageRateLimitPerMinute: 60}, fakePinger{}, h, nil, &productRateStore{allowed: true}, pkgmiddleware.CurrentWorkspaceMembership(pool))
	call := func(method, path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
	}
	consent := "/api/v1/analytics/product-usage/consent"
	events := "/api/v1/workspaces/" + tenant + "/analytics/product-usage/events"
	body := func() string {
		b, _ := json.Marshal(domain.ProductUsageBatch{Events: []domain.ProductUsageInput{{EventID: uuid.NewString(), EventType: "activity_heartbeat", SessionID: uuid.NewString(), RouteKey: "live-studio", DeviceClass: "desktop", OccurredAt: time.Now().UTC()}}})
		return string(b)
	}
	call("GET", consent, "", 200)
	call("POST", events, body(), 403)
	call("POST", consent, `{"status":"granted"}`, 200)
	call("POST", events, body(), 200)
	if sink.writes != 1 {
		t.Fatal("valid grant + membership did not write")
	}
	exec(`DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, tenant, user)
	call("POST", events, body(), 403)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'member')`, tenant, user)
	call("POST", consent, `{"status":"denied"}`, 200)
	call("POST", events, body(), 403)
	if sink.writes != 1 {
		t.Fatal("revoked or removed member wrote")
	}
}
