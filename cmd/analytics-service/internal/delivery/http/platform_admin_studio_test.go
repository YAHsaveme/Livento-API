package httpdelivery

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
)

func TestStudioProducerContractAndNoDataSemantics(t *testing.T) {
	repo := &productHTTPRepo{}
	h := NewHandler(nil, 366, WithProductUsageService(usecase.NewProductUsageService(repo, repo, strings.Repeat("s", 32), 90)))
	r := chi.NewRouter()
	h.RegisterPlatformAdminRoutes(r, strings.Repeat("k", 32))
	now := time.Now().UTC()
	path := "/internal/v1/platform-admin/analytics/studio?from=" + now.Add(-time.Hour).Format(time.RFC3339Nano) + "&to=" + now.Format(time.RFC3339Nano) + "&bucket=day"
	req := httptest.NewRequest("GET", path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("internal source exposed")
	}
	req.Header.Set("X-Livento-Platform-Admin-Secret", strings.Repeat("k", 32))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var out struct {
		Success bool                          `json:"success"`
		Data    domain.AnalyticsSurfaceReport `json:"data"`
	}
	d := json.NewDecoder(w.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Success || out.Data.Summary.Population != studioPopulation || out.Data.Summary.Users.ConsentCoverage == nil || out.Data.Summary.Funnel.LiveSucceeded.Value != nil {
		t.Fatal("invalid report")
	}
	s := h.studioSummary(domain.ProductUsageStats{}, domain.TimeRange{From: now.Add(-time.Hour), To: now}, now, domain.ProductConsentCoverage{Availability: "unknown"})
	if s.Users.Value != nil || s.Users.Reason != "no_data" || s.TopFeatures.Availability != "unknown" {
		t.Fatal("no data became zero")
	}
}

func TestStudioActiveDoesNotInventCompleteHeartbeatCoverage(t *testing.T) {
	h := NewHandler(nil, 366)
	now := time.Now().UTC()
	p := domain.TimeRange{From: now.Add(-time.Hour), To: now}
	stats := domain.ProductUsageStats{Events: 2, ActiveNow: 1, Sessions2m: 1, TotalSessions2m: 2}
	s := h.studioSummary(stats, p, now, domain.ProductConsentCoverage{})
	if s.ActiveNow.Value != nil || s.ActiveNow.Reason != "heartbeat_session_coverage_incomplete" {
		t.Fatal("session without heartbeat falsely counted as covered")
	}
	stats.TotalSessions2m = 1
	s = h.studioSummary(stats, p, now, domain.ProductConsentCoverage{})
	if s.ActiveNow.Value == nil || *s.ActiveNow.Value != 1 || *s.ActiveNow.TotalSessions != 1 || *s.ActiveNow.CoveredSessions != 1 {
		t.Fatal("complete heartbeat coverage not measurable")
	}
}
