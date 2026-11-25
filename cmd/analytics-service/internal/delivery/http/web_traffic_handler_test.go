package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
)

type webTrafficHTTPRepositoryStub struct {
	events []domain.WebTrafficEvent
}

func (r *webTrafficHTTPRepositoryStub) WriteWebTrafficEvents(_ context.Context, events []domain.WebTrafficEvent) error {
	r.events = append(r.events, events...)
	return nil
}

func (*webTrafficHTTPRepositoryStub) WebTrafficReport(context.Context, string, string, domain.TimeRange) (domain.WebTrafficReport, error) {
	return domain.WebTrafficReport{}, nil
}

func newWebTrafficHTTPHandler(repository *webTrafficHTTPRepositoryStub, maxBodyBytes int64) *WebTrafficIngestHandler {
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	service := usecase.NewWebTrafficService(repository, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	return NewWebTrafficIngestHandler(service, WebTrafficIngestOptions{
		AllowedOrigins: []string{"https://livento.vn"}, SecureCookie: true,
		CookieMaxAgeDays: 90, MaxBodyBytes: maxBodyBytes,
	})
}

func TestWebTrafficConsentUsesHttpOnlyCookiesAndDeletesVisitorOnDenial(t *testing.T) {
	handler := newWebTrafficHTTPHandler(&webTrafficHTTPRepositoryStub{}, 1024)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/analytics/web-traffic/consent", strings.NewReader(`{"status":"denied"}`))
	request.Header.Set("Origin", "https://livento.vn")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	handler.Consent(recorder, request)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 2 || cookies[0].Name != webAnalyticsConsentCookie || cookies[0].Value != "denied" || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("consent cookies = %#v", cookies)
	}
	if cookies[1].Name != webAnalyticsVisitorCookie || cookies[1].MaxAge != -1 {
		t.Fatalf("visitor deletion cookie = %#v", cookies[1])
	}
}

func TestWebTrafficCollectAcceptsConsentedPseudonymousEvent(t *testing.T) {
	repository := &webTrafficHTTPRepositoryStub{}
	handler := newWebTrafficHTTPHandler(repository, 4096)
	body := `{"events":[{"event_id":"8ad6815c-0b54-4aa8-96c8-8c7896fbce60","event_type":"page_view","session_id":"69add858-13ec-43bb-8c3c-ae056a79d590","path":"/","device_class":"desktop","occurred_at":"2026-08-31T08:59:59Z"}]}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/analytics/web-traffic/events", strings.NewReader(body))
	request.Header.Set("Origin", "https://livento.vn")
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: webAnalyticsConsentCookie, Value: "granted"})
	recorder := httptest.NewRecorder()

	handler.Collect(recorder, request)

	if recorder.Code != http.StatusAccepted || len(repository.events) != 1 {
		t.Fatalf("status=%d stored=%d body=%s", recorder.Code, len(repository.events), recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != webAnalyticsVisitorCookie || !cookies[0].HttpOnly {
		t.Fatalf("visitor cookie = %#v", cookies)
	}
}

func TestWebTrafficCollectHonorsPrivacySignalsBeforeWriting(t *testing.T) {
	repository := &webTrafficHTTPRepositoryStub{}
	handler := newWebTrafficHTTPHandler(repository, 1024)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/analytics/web-traffic/events", strings.NewReader("{}"))
	request.Header.Set("Sec-GPC", "1")
	recorder := httptest.NewRecorder()

	handler.Collect(recorder, request)

	if recorder.Code != http.StatusNoContent || len(repository.events) != 0 {
		t.Fatalf("status=%d stored=%d", recorder.Code, len(repository.events))
	}
}

func TestWebTrafficEndpointsRejectUnknownOriginAndOversizedBody(t *testing.T) {
	handler := newWebTrafficHTTPHandler(&webTrafficHTTPRepositoryStub{}, 64)
	for _, test := range []struct {
		name   string
		origin string
		body   string
		want   int
	}{
		{name: "origin", origin: "https://evil.example", body: `{"status":"granted"}`, want: http.StatusForbidden},
		{name: "body", origin: "https://livento.vn", body: `{"status":"` + strings.Repeat("x", 128) + `"}`, want: http.StatusRequestEntityTooLarge},
		{name: "trailing body", origin: "https://livento.vn", body: `{"status":"granted"}` + strings.Repeat(" ", 128), want: http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/consent", strings.NewReader(test.body))
			request.Header.Set("Origin", test.origin)
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			handler.Consent(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("status=%d want=%d body=%s", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
}

func (*webTrafficHTTPRepositoryStub) WebTrafficQuality(context.Context, string, string, domain.TimeRange) (domain.WebTrafficQuality, error) {
	return domain.WebTrafficQuality{}, nil
}
