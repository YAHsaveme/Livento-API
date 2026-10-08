package httpdelivery

import (
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
	"github.com/livento/livento/pkg/safeerr"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func internalRouter(secret string) http.Handler {
	r := chi.NewRouter()
	r.Route("/internal/v1", NewFacebookLiveInternalHandler(nil, secret).RegisterRoutes)
	return r
}

func TestFacebookLiveInternalRoutesRequireTheBearerSecret(t *testing.T) {
	paths := []struct{ method, path string }{
		{http.MethodGet, "/internal/v1/facebook-live/sessions/t/s/live-binding"},
		{http.MethodGet, "/internal/v1/facebook-live/sessions/t/s/live-health"},
		{http.MethodPost, "/internal/v1/facebook-live/sessions/t/s/live-publish"},
		{http.MethodPost, "/internal/v1/facebook-live/sessions/t/s/live-end"},
	}
	for _, p := range paths {
		for name, header := range map[string]string{"missing": "", "wrong": "Bearer nope", "owner jwt shaped": "Bearer eyJhbGciOi.x.y"} {
			req := httptest.NewRequest(p.method, p.path, nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			internalRouter("internal-secret").ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s) = %d", p.method, p.path, name, rec.Code)
			}
		}
		// Unconfigured secret disables the route instead of opening it.
		rec := httptest.NewRecorder()
		internalRouter("").ServeHTTP(rec, httptest.NewRequest(p.method, p.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s unconfigured = %d", p.path, rec.Code)
		}
		// Authorized but the lifecycle is not configured: unavailable, never a panic.
		req := httptest.NewRequest(p.method, p.path, nil)
		req.Header.Set("Authorization", "Bearer internal-secret")
		rec = httptest.NewRecorder()
		internalRouter("internal-secret").ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "rtmp") {
			t.Errorf("%s no service = %d %s", p.path, rec.Code, rec.Body)
		}
	}
}

// G2: arbitrary provider strings in the binding and health views come out only as an enum word.
func TestInternalViewsEmitOnlyEnumShapes(t *testing.T) {
	status := regexp.MustCompile(`^$|^[A-Z][A-Z0-9_]{0,39}$`)
	health := regexp.MustCompile(`^$|^[a-z][a-z0-9_]{0,23}$`)
	for _, hostile := range safeerr.HostileStrings() {
		v := viewOf(&domain.FacebookLiveBinding{ProviderStatus: hostile})
		if !status.MatchString(v.ProviderStatus) || strings.Contains(v.ProviderStatus, "kq9z") {
			t.Errorf("binding provider_status from %q = %q", hostile, v.ProviderStatus)
		}
		h := healthView(hostile, hostile)
		if !status.MatchString(h["provider_status"]) || !health.MatchString(h["stream_health"]) || len(h) != 2 {
			t.Errorf("health view from %q = %v", hostile, h)
		}
	}
}

func TestLogProviderErrorDoesNotRepeatTheSameFailureWithinAMinute(t *testing.T) {
	providerErrorLog.key = ""
	logProviderError(errors.New("boom https://x?access_token=SECRET"))
	first := providerErrorLog.last
	if strings.Contains(providerErrorLog.key, "SECRET") {
		t.Fatalf("a token must never reach the log key: %q", providerErrorLog.key)
	}
	logProviderError(errors.New("boom https://x?access_token=SECRET"))
	if !providerErrorLog.last.Equal(first) {
		t.Fatal("the same failure class must not be logged again within a minute")
	}
	logProviderError(&facebookapi.APIError{StatusCode: 400, Code: 190, Subcode: 460})
	if providerErrorLog.key != "graph http=400 code=190 subcode=460" {
		t.Fatalf("graph failure must log only numeric fields, got %q", providerErrorLog.key)
	}
}

func TestKnownProviderCauseNeverEchoesFreeText(t *testing.T) {
	got := knownProviderCause(fmt.Errorf("load binding for alice@example.com: %w", errors.New("invalid input syntax for type uuid: alice@example.com")))
	if strings.Contains(got, "alice") || strings.Contains(got, "@") {
		t.Fatalf("free text leaked into the cause: %q", got)
	}
	if got := knownProviderCause(fmt.Errorf("verify Facebook live before health: %w", errors.New("x"))); got != "verify Facebook live before health" {
		t.Fatalf("known cause not recognised: %q", got)
	}
}
