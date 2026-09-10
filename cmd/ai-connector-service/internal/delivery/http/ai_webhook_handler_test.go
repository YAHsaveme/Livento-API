package http

import (
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type stubAIWebhookReceiver struct{}

func (stubAIWebhookReceiver) Accept(context.Context, domain.AIWebhookAcceptInput) (*domain.AIWebhookReceiveResult, error) {
	return &domain.AIWebhookReceiveResult{Status: "accepted"}, nil
}

func (stubAIWebhookReceiver) Process(context.Context, domain.AIWebhookEvent) error {
	return nil
}

func TestAIWebhookHandlerRegistersExactRoute(t *testing.T) {
	router := chi.NewRouter()
	handler := NewAIWebhookHandler(
		stubAIWebhookReceiver{},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	handler.RegisterRoutes(router)

	request := httptest.NewRequest(stdhttp.MethodPost, "/webhooks/ai/events", strings.NewReader(`{}`))
	responseRecorder := httptest.NewRecorder()
	router.ServeHTTP(responseRecorder, request)

	if responseRecorder.Code != stdhttp.StatusAccepted {
		t.Fatalf("expected status %d, got %d", stdhttp.StatusAccepted, responseRecorder.Code)
	}
}
