package httpdelivery

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/config"
)

func TestInternalEntitlementEndpointFailsClosedWithoutValidSecret(t *testing.T) {
	handler := NewHandler(nil, config.JWTConfig{}, "expected-secret")
	router := chi.NewRouter()
	handler.RegisterRoutes(router)

	for _, secret := range []string{"", "wrong-secret"} {
		request := httptest.NewRequest(
			http.MethodPost,
			"/internal/v1/entitlements/consume",
			strings.NewReader(`{"tenant_id":"00000000-0000-0000-0000-000000000001","entitlement_key":"ai_hosts","event_key":"event-0001","quantity":1}`),
		)
		request.Header.Set("Content-Type", "application/json")
		if secret != "" {
			request.Header.Set("X-Livento-Internal-Secret", secret)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("secret %q status = %d, want 401", secret, recorder.Code)
		}
	}
}

func TestInternalCreditRetryEndpointFailsClosedWithoutValidSecret(t *testing.T) {
	handler := NewHandler(nil, config.JWTConfig{}, "expected-secret")
	router := chi.NewRouter()
	handler.RegisterRoutes(router)
	for _, secret := range []string{"", "wrong-secret"} {
		request := httptest.NewRequest(http.MethodPost, "/internal/v1/payments/orders/00000000-0000-0000-0000-000000000001/retry-credit", nil)
		if secret != "" {
			request.Header.Set("X-Livento-Internal-Secret", secret)
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("secret %q status = %d, want 401", secret, recorder.Code)
		}
	}
}

func TestDecodeJSONRejectsOversizedBody(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"value":"`+strings.Repeat("x", 70<<10)+`"}`))
	recorder := httptest.NewRecorder()
	var destination map[string]string
	if err := decodeJSON(recorder, request, &destination); err == nil {
		t.Fatal("oversized request body must be rejected")
	}
}
