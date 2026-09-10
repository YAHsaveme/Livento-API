package httpdelivery

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

type httpMetricsRepositoryStub struct{}

func (*httpMetricsRepositoryStub) ViewerMetrics(context.Context, string, domain.ViewerQuery) (domain.ViewerSummary, []domain.ViewerPoint, error) {
	return domain.ViewerSummary{LatestViewers: 10}, []domain.ViewerPoint{}, nil
}

func (*httpMetricsRepositoryStub) LatencyMetrics(context.Context, string, domain.LatencyQuery) (domain.LatencySummary, []domain.LatencyPoint, error) {
	return domain.LatencySummary{SampleCount: 5, P95MS: 100}, []domain.LatencyPoint{}, nil
}

func (*httpMetricsRepositoryStub) CostMetrics(context.Context, string, domain.CostQuery) (domain.CostAggregate, []domain.CostBucket, []domain.CostGroup, error) {
	return domain.CostAggregate{TotalMicros: 250_000, EventCount: 1}, []domain.CostBucket{}, []domain.CostGroup{}, nil
}

func TestSpecializedAnalyticsRoutes(t *testing.T) {
	const secret = "analytics-metrics-secret"
	queryService := usecase.NewQueryService(&queryRepositoryStub{}, time.Second)
	metricsService := usecase.NewMetricsService(&httpMetricsRepositoryStub{}, time.Second)
	handler := NewHandler(queryService, 366, WithMetricsService(metricsService))
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/analytics", func(r chi.Router) {
		r.Use(pkgmiddleware.Auth(config.JWTConfig{Secret: secret}))
		handler.RegisterRoutes(r)
	})

	for _, path := range []string{"/viewers", "/latency", "/cost"} {
		request := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-a/analytics"+path, nil)
		request.Header.Set("Authorization", "Bearer "+signedToken(t, secret, "tenant-a"))
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"success":true`) {
			t.Fatalf("%s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
}

func TestCostRouteRejectsUnsupportedGroupBy(t *testing.T) {
	const secret = "analytics-metrics-secret"
	handler := NewHandler(
		usecase.NewQueryService(&queryRepositoryStub{}, time.Second), 366,
		WithMetricsService(usecase.NewMetricsService(&httpMetricsRepositoryStub{}, time.Second)),
	)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/analytics", func(r chi.Router) {
		r.Use(pkgmiddleware.Auth(config.JWTConfig{Secret: secret}))
		handler.RegisterRoutes(r)
	})
	request := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-a/analytics/cost?group_by=raw_sql", nil)
	request.Header.Set("Authorization", "Bearer "+signedToken(t, secret, "tenant-a"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestWriteJSONRejectsNonFinitePayload(t *testing.T) {
	response := httptest.NewRecorder()

	writeJSON(response, http.StatusOK, map[string]any{"value": math.NaN()})

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("fallback response is not valid JSON: %v", err)
	}
	if payload["success"] != false {
		t.Fatalf("payload=%#v, want success=false", payload)
	}
}
