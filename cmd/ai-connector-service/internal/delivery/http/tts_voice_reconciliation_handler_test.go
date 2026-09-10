package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

type fakeTTSVoiceReconciliationStatusProvider struct{}

func (fakeTTSVoiceReconciliationStatusProvider) Status(context.Context) usecase.TTSVoiceProfileReconciliationStatus {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	return usecase.TTSVoiceProfileReconciliationStatus{
		Ready: true, LastSweepAt: &now,
		Counts: domain.TTSVoiceReconciliationCounts{OperatorReview: 2, RetryWait: 1},
	}
}

func TestTTSVoiceReconciliationStatusIsProtectedAndAggregateOnly(t *testing.T) {
	router := chi.NewRouter()
	handler := NewTTSVoiceReconciliationHandler(fakeTTSVoiceReconciliationStatusProvider{}, "operator-secret")
	handler.RegisterRoutes(router)

	unauthorized := httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/status", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", unauthorized.Code)
	}

	request := httptest.NewRequest(http.MethodGet, "/status", nil)
	request.Header.Set("X-Livento-Internal-Secret", "operator-secret")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"operator_review":2`) {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	for _, forbidden := range []string{"tenant_id", "profile_id", "provider_profile_id", "provider-secret"} {
		if strings.Contains(recorder.Body.String(), forbidden) {
			t.Fatalf("operator aggregate leaked %q: %s", forbidden, recorder.Body.String())
		}
	}
}
