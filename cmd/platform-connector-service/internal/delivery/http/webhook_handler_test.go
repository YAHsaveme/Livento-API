package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/platformwebhooks"
)

func TestPlatformWebhookHandlerReturnsTwitchChallenge(t *testing.T) {
	router := chi.NewRouter()
	NewPlatformWebhookHandler(webhookUsecaseStub{}).RegisterRoutes(router)
	body := `{"challenge":"challenge-value","subscription":{"type":"channel.chat.message"}}`
	request := httptest.NewRequest(http.MethodPost, "/webhook/twitch", strings.NewReader(body))
	request.Header.Set(platformwebhooks.TwitchMessageTypeHeader, platformwebhooks.TwitchMessageTypeVerification)
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	if strings.TrimSpace(response.Body.String()) != "challenge-value" {
		t.Fatalf("body = %q, want challenge-value", response.Body.String())
	}
}

func TestPlatformWebhookHandlerRequestsRetryWhileClaimIsLeased(t *testing.T) {
	router := chi.NewRouter()
	NewPlatformWebhookHandler(webhookUsecaseErrorStub{err: domain.ErrWebhookProcessing}).RegisterRoutes(router)
	request := httptest.NewRequest(http.MethodPost, "/webhook/twitch", strings.NewReader(`{"event":{}}`))
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if response.Header().Get("Retry-After") != "2" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("retry headers = %v", response.Header())
	}
}

type webhookUsecaseStub struct{}

func (webhookUsecaseStub) VerifyChallenge(context.Context, domain.WebhookChallengeRequest) (string, error) {
	return "", nil
}

func (webhookUsecaseStub) ReceiveWebhook(context.Context, string, map[string][]string, []byte) error {
	return nil
}

type webhookUsecaseErrorStub struct{ err error }

func (s webhookUsecaseErrorStub) VerifyChallenge(context.Context, domain.WebhookChallengeRequest) (string, error) {
	return "", s.err
}

func (s webhookUsecaseErrorStub) ReceiveWebhook(context.Context, string, map[string][]string, []byte) error {
	return s.err
}
