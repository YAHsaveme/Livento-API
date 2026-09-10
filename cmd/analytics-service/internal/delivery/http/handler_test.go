package httpdelivery

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

type queryRepositoryStub struct{ overviewCalls int }

func (r *queryRepositoryStub) Overview(context.Context, string, domain.TimeRange) (domain.Overview, error) {
	r.overviewCalls++
	return domain.Overview{}, nil
}
func (*queryRepositoryStub) TimeSeries(context.Context, string, string, string, domain.TimeRange) ([]domain.TimeSeriesPoint, error) {
	return nil, domain.ErrInvalidQuery
}
func (*queryRepositoryStub) UsageBreakdown(context.Context, string, domain.TimeRange) ([]domain.BreakdownItem, error) {
	return nil, nil
}
func (*queryRepositoryStub) PlatformBreakdown(context.Context, string, domain.TimeRange) ([]domain.BreakdownItem, error) {
	return nil, nil
}
func (*queryRepositoryStub) StreamSummary(context.Context, string, string) (domain.StreamSummary, error) {
	return domain.StreamSummary{}, nil
}

func TestParsePeriodDefaultsToSevenDays(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	req := httptest.NewRequest("GET", "/analytics", nil)
	period, err := parsePeriod(req, now, 366)
	if err != nil {
		t.Fatal(err)
	}
	if period.To.Sub(period.From) != 7*24*time.Hour {
		t.Fatalf("period = %s", period.To.Sub(period.From))
	}
}

func TestParsePeriodRejectsOversizedRange(t *testing.T) {
	req := httptest.NewRequest("GET", "/analytics?from=2025-01-01T00:00:00Z&to=2026-07-01T00:00:00Z", nil)
	if _, err := parsePeriod(req, time.Now(), 366); err == nil {
		t.Fatal("expected oversized range error")
	}
}

func TestAnalyticsRoutesRejectCrossTenantToken(t *testing.T) {
	const secret = "analytics-test-secret"
	repository := &queryRepositoryStub{}
	handler := NewHandler(usecase.NewQueryService(repository, time.Second), 366)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/analytics", func(r chi.Router) {
		r.Use(pkgmiddleware.Auth(config.JWTConfig{Secret: secret}))
		handler.RegisterRoutes(r)
	})

	token := signedToken(t, secret, "tenant-a")
	request := httptest.NewRequest("GET", "/workspaces/tenant-b/analytics/overview", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 403 || repository.overviewCalls != 0 {
		t.Fatalf("status=%d calls=%d", response.Code, repository.overviewCalls)
	}
}

func TestTimeSeriesReturnsBadRequestForUnsupportedMetric(t *testing.T) {
	const secret = "analytics-test-secret"
	handler := NewHandler(usecase.NewQueryService(&queryRepositoryStub{}, time.Second), 366)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/analytics", func(r chi.Router) {
		r.Use(pkgmiddleware.Auth(config.JWTConfig{Secret: secret}))
		handler.RegisterRoutes(r)
	})
	request := httptest.NewRequest("GET", "/workspaces/tenant-a/analytics/timeseries?metric=drop-table", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, secret, "tenant-a"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 400 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
}

func signedToken(t *testing.T, secret, tenantID string) string {
	t.Helper()
	claims := pkgmiddleware.Claims{
		TokenType: "access",
		UserID:    "analytics-test-user",
		TenantID:  tenantID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "analytics-test-user",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return token
}
