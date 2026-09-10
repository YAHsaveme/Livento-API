package http

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

type ttsVoiceReconciliationStatusProvider interface {
	Status(context.Context) usecase.TTSVoiceProfileReconciliationStatus
}

// TTSVoiceReconciliationHandler exposes aggregate operational state only. It
// intentionally omits tenant, local-profile, and provider-profile identifiers.
type TTSVoiceReconciliationHandler struct {
	provider ttsVoiceReconciliationStatusProvider
	secret   string
}

func NewTTSVoiceReconciliationHandler(provider ttsVoiceReconciliationStatusProvider, secret string) *TTSVoiceReconciliationHandler {
	return &TTSVoiceReconciliationHandler{provider: provider, secret: strings.TrimSpace(secret)}
}

func (h *TTSVoiceReconciliationHandler) RegisterRoutes(r chi.Router) {
	r.With(h.authorize).Get("/status", h.Status)
}

func (h *TTSVoiceReconciliationHandler) Status(w http.ResponseWriter, r *http.Request) {
	if h.provider == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "TTS_VOICE_RECONCILIATION_DISABLED", "TTS voice reconciliation is not configured")
		return
	}
	status := h.provider.Status(r.Context())
	httpStatus := http.StatusOK
	if !status.Ready {
		httpStatus = http.StatusServiceUnavailable
	}
	response.JSON(w, r, httpStatus, status)
}

func (h *TTSVoiceReconciliationHandler) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.secret == "" {
			response.Error(w, r, http.StatusServiceUnavailable, "OPERATOR_API_DISABLED", "AI runtime operator API is not configured")
			return
		}
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
			return
		}
		next.ServeHTTP(w, r)
	})
}
