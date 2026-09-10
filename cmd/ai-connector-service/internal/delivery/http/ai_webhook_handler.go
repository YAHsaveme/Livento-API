package http

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	liventomw "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type AIWebhookHandler struct {
	receiver domain.AIWebhookReceiver
	logger   *slog.Logger
}

func NewAIWebhookHandler(receiver domain.AIWebhookReceiver, logger *slog.Logger) *AIWebhookHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &AIWebhookHandler{
		receiver: receiver,
		logger:   logger,
	}
}

func (h *AIWebhookHandler) RegisterRoutes(r chi.Router) {
	r.Post("/webhooks/ai/events", h.HandleEvent)
}

func (h *AIWebhookHandler) HandleEvent(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Error("failed to read webhook body", "error", err)
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "unable to read body")
		return
	}

	result, err := h.receiver.Accept(r.Context(), domain.AIWebhookAcceptInput{
		Body:              body,
		SignatureHeader:   r.Header.Get("X-AI-Signature"),
		TimestampHeader:   r.Header.Get("X-AI-Timestamp"),
		EventIDHeader:     r.Header.Get("X-AI-Event-Id"),
		SignatureVerified: liventomw.IsAIHMACVerified(r.Context()),
	})
	if err != nil {
		h.handleAcceptError(w, r, err)
		return
	}

	if result.Acquired {
		event := result.Event
		go func() {
			if err := h.receiver.Process(contextWithoutRequest(), event); err != nil {
				h.logger.Error("failed to process AI webhook event",
					"event_id", event.EventID,
					"event_type", event.EventType,
					"error", err,
				)
			}
		}()
	}

	status := http.StatusAccepted
	response.JSON(w, r, status, map[string]any{
		"status":     result.Status,
		"reason":     result.Reason,
		"event_id":   result.EventID,
		"event_type": result.EventType,
		"duplicate":  result.Duplicate,
	})
}

func (h *AIWebhookHandler) handleAcceptError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrAIWebhookUnauthorized):
		h.logger.Warn("AI webhook authorization failed", "error", err)
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid AI webhook signature")
	case errors.Is(err, domain.ErrAIWebhookInvalid):
		h.logger.Warn("AI webhook validation failed", "error", err)
		response.Error(w, r, http.StatusBadRequest, "INVALID_WEBHOOK", err.Error())
	case errors.Is(err, domain.ErrAIWebhookConflict):
		h.logger.Warn("AI webhook event conflict", "error", err)
		response.Error(w, r, http.StatusConflict, "WEBHOOK_CONFLICT", err.Error())
	default:
		h.logger.Error("failed to handle webhook event",
			"error", err,
		)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to accept AI webhook")
	}
}

func contextWithoutRequest() context.Context {
	return context.Background()
}
