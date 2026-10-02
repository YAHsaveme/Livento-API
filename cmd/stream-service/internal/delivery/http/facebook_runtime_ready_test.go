package httpdelivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	httpdelivery "github.com/livento/livento/cmd/stream-service/internal/delivery/http"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type deniedReadyUsecase struct {
	domain.StreamUsecase
	err error
}

func (u deniedReadyUsecase) ConfirmRuntimeReady(context.Context, string, string, domain.RuntimeCallback) (*domain.StreamSession, error) {
	return nil, u.err
}
func (u deniedReadyUsecase) FailFromRuntime(context.Context, string, string, domain.RuntimeCallback) (*domain.StreamSession, error) {
	return nil, u.err
}
func (u deniedReadyUsecase) GetSession(context.Context, string, string) (*domain.StreamSession, error) {
	return &domain.StreamSession{Status: domain.StatusReady}, nil
}

// ai-connector treats 409 as final and retries other failures: a permanent
// binding rejection must be 409 and a contended binding lock must be retried.
func TestRuntimeCallbacksDoNotAcknowledgeInvalidFacebookBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"required", domain.ErrFacebookLiveBindingRequired, 409, "FACEBOOK_LIVE_BINDING_REQUIRED"},
		{"busy", domain.ErrFacebookLiveBindingBusy, 503, "FACEBOOK_LIVE_BINDING_BUSY"},
		{"revoked", domain.ErrPlatformBindingDenied, 409, "PLATFORM_BINDING_FORBIDDEN"},
	} {
		handler := httpdelivery.NewInternalAIRuntimeHandler(deniedReadyUsecase{err: tc.err}, "fixture-secret", nil)
		for _, callback := range []struct {
			path   string
			body   string
			handle http.HandlerFunc
		}{
			{"/runtime-ready", `{"tenant_id":"tenant","stream_session_id":"session","ai_session_id":"runtime","generation":"generation"}`, handler.MarkReady},
			{"/runtime-failed", `{"tenant_id":"tenant","stream_session_id":"session","generation":"generation"}`, handler.MarkFailed},
		} {
			t.Run(tc.name+callback.path, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, callback.path, strings.NewReader(callback.body))
				request.Header.Set("X-Livento-Internal-Secret", "fixture-secret")
				response := httptest.NewRecorder()
				callback.handle(response, request)
				if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) {
					t.Fatalf("already-READY session must still fail binding gate: %d %s", response.Code, response.Body.String())
				}
			})
		}
	}
}
