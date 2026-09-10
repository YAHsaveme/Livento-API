package httpdelivery

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/platformwebhooks"
)

const maxWebhookBodyBytes = 2 << 20

type PlatformWebhookHandler struct {
	usecase domain.PlatformWebhookUsecase
}

func NewPlatformWebhookHandler(usecase domain.PlatformWebhookUsecase) *PlatformWebhookHandler {
	return &PlatformWebhookHandler{usecase: usecase}
}

func (h *PlatformWebhookHandler) RegisterRoutes(r chi.Router) {
	r.Get("/webhook/{platform}", h.VerifyChallenge)
	r.Post("/webhook/{platform}", h.ReceiveWebhook)

	r.Get("/webhooks/{platform}", h.VerifyChallenge)
	r.Post("/webhooks/{platform}", h.ReceiveWebhook)
}

func (h *PlatformWebhookHandler) VerifyChallenge(w http.ResponseWriter, r *http.Request) {
	challenge, err := h.usecase.VerifyChallenge(r.Context(), domain.WebhookChallengeRequest{
		Platform:    chi.URLParam(r, "platform"),
		Mode:        r.URL.Query().Get("hub.mode"),
		Challenge:   r.URL.Query().Get("hub.challenge"),
		VerifyToken: r.URL.Query().Get("hub.verify_token"),
		Topic:       r.URL.Query().Get("hub.topic"),
	})
	if err != nil {
		h.writeWebhookError(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(challenge))
}

func (h *PlatformWebhookHandler) ReceiveWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBodyBytes))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	defer r.Body.Close()

	if err := h.usecase.ReceiveWebhook(r.Context(), chi.URLParam(r, "platform"), map[string][]string(r.Header), rawBody); err != nil {
		h.writeWebhookError(w, err)
		return
	}
	if strings.EqualFold(chi.URLParam(r, "platform"), domain.PlatformTwitch) &&
		strings.EqualFold(r.Header.Get(platformwebhooks.TwitchMessageTypeHeader), platformwebhooks.TwitchMessageTypeVerification) {
		envelope, _, err := platformwebhooks.ParseTwitchEventSub(rawBody)
		if err != nil || strings.TrimSpace(envelope.Challenge) == "" {
			h.writeWebhookError(w, domain.ErrValidation)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(envelope.Challenge))
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (h *PlatformWebhookHandler) writeWebhookError(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case errors.Is(err, domain.ErrUnsupportedPlatform):
		http.Error(w, "unsupported platform", http.StatusNotFound)
	case errors.Is(err, domain.ErrWebhookNotConfigured):
		http.Error(w, "webhook not configured", http.StatusServiceUnavailable)
	case errors.Is(err, domain.ErrWebhookSignatureInvalid):
		http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
	case errors.Is(err, domain.ErrValidation):
		http.Error(w, "invalid webhook request", http.StatusBadRequest)
	case errors.Is(err, domain.ErrWebhookProcessing):
		w.Header().Set("Retry-After", "2")
		http.Error(w, "webhook processing is already in progress", http.StatusServiceUnavailable)
	case errors.Is(err, domain.ErrProviderSubscriptionNotFound),
		errors.Is(err, domain.ErrProviderSubscriptionMismatch),
		errors.Is(err, domain.ErrProviderSubscriptionNotConfirmed):
		w.Header().Set("Retry-After", "2")
		http.Error(w, "provider subscription binding is not ready", http.StatusServiceUnavailable)
	default:
		http.Error(w, "webhook processing failed", http.StatusInternalServerError)
	}
}
