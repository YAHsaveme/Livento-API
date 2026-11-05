package httpdelivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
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

func TestPaymentCapabilitiesEndpointIsPublicAndNoStore(t *testing.T) {
	customerUsecase := usecase.NewCustomerUsecase(nil, nil, nil, nil, usecase.Config{})
	handler := NewHandler(customerUsecase, config.JWTConfig{}, "expected-secret")
	router := chi.NewRouter()
	handler.RegisterRoutes(router)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/customer/payments/capabilities", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Version   int   `json:"version"`
			Providers []any `json:"providers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Success || body.Data.Version != 1 || body.Data.Providers == nil {
		t.Fatalf("unexpected envelope: %+v", body)
	}
}

func TestPlanChangedReturnsReadableConflict(t *testing.T) {
	h := NewHandler(nil, config.JWTConfig{}, "")
	for _, err := range []error{domain.ErrPlanChanged, fmt.Errorf("checkout: %w", domain.ErrPlanChanged)} {
		recorder := httptest.NewRecorder()
		h.handleError(recorder, httptest.NewRequest(http.MethodPost, "/", nil), err)
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusConflict || body.Error.Code != "PLAN_CHANGED" || body.Error.Message != "Thông tin gói vừa thay đổi. Vui lòng tải lại gói và thử thanh toán." {
			t.Fatalf("unexpected conflict: %d %s", recorder.Code, recorder.Body.String())
		}
	}
}
