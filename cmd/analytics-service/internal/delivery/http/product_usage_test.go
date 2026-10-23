package httpdelivery

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type productHTTPRepo struct {
	status string
	writes int
}

func (f *productHTTPRepo) Consent(context.Context, string) (domain.ProductConsent, error) {
	return domain.ProductConsent{Status: f.status}, nil
}
func (f *productHTTPRepo) SetConsent(_ context.Context, _ string, status, version string) (domain.ProductConsent, error) {
	f.status = status
	return domain.ProductConsent{Status: status, PolicyVersion: version}, nil
}
func (f *productHTTPRepo) WithGranted(_ context.Context, _ string, write func(time.Time) error) error {
	if f.status != "granted" {
		return domain.ErrProductConsentRequired
	}
	return write(time.Now().Add(-time.Hour))
}
func (f *productHTTPRepo) WriteProductUsage(context.Context, []domain.ProductUsageEvent) error {
	f.writes++
	return nil
}
func (f *productHTTPRepo) ProductUsageReport(context.Context, domain.TimeRange, time.Time) (domain.ProductUsageStats, error) {
	return domain.ProductUsageStats{Events: 3, Users: 1, Sessions: 1, CoveredSessions: 1, EngagedSeconds: 30, ActiveNow: 1, Sessions2m: 1, Points: []domain.ProductUsagePoint{}}, nil
}
func TestProductUsageHTTPConsentSchemaForbiddenAndDisabled(t *testing.T) {
	repo := &productHTTPRepo{}
	h := NewHandler(nil, 366, WithProductUsageService(usecase.NewProductUsageService(repo, repo, strings.Repeat("s", 32), 90)))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), pkgmiddleware.UserIDKey, "11111111-1111-4111-8111-111111111111")
			ctx = context.WithValue(ctx, pkgmiddleware.TenantIDsKey, []string{"22222222-2222-4222-8222-222222222222"})
			ctx = context.WithValue(ctx, pkgmiddleware.TenantRoleKey, "member")
			ctx = context.WithValue(ctx, pkgmiddleware.TenantIDKey, "22222222-2222-4222-8222-222222222222")
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Post("/workspaces/{tenantID}/events", h.ProductEvents)
	event := `{"events":[{"event_id":"33333333-3333-4333-8333-333333333333","session_id":"44444444-4444-4444-8444-444444444444","event_type":"activity_heartbeat","route_key":"live-studio","device_class":"desktop","occurred_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}]}`
	for _, tc := range []struct {
		body string
		code int
	}{{event, 403}, {strings.Replace(event, `"device_class"`, `"email"`, 1), 400}, {event + ` {}`, 400}, {strings.Repeat(" ", 33<<10) + event, 413}} {
		r := httptest.NewRequest("POST", "/workspaces/22222222-2222-4222-8222-222222222222/events", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("code=%d want=%d body=%s", w.Code, tc.code, w.Body.String())
		}
	}
	if repo.writes != 0 {
		t.Fatal("wrote without consent")
	}
	w := httptest.NewRecorder()
	NewHandler(nil, 366).ProductConsent(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "PRODUCT_USAGE_DISABLED") {
		t.Fatal("disabled source not explicit")
	}
}
