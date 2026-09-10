package httpdelivery

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

// InternalAIWebhookHandler receives internal HTTP calls from ai-connector-service.
type InternalAIWebhookHandler struct {
	assetUsecase domain.SessionAssetUsecase
	secret       string
	logger       *slog.Logger
}

func NewInternalAIWebhookHandler(u domain.SessionAssetUsecase, secret string, logger *slog.Logger) *InternalAIWebhookHandler {
	return &InternalAIWebhookHandler{
		assetUsecase: u,
		secret:       strings.TrimSpace(secret),
		logger:       logger,
	}
}

func (h *InternalAIWebhookHandler) RegisterRoutes(r chi.Router) {
	// e.g. mounted at /internal/ai/artifact-ready (internal network only, no public exposure)
	r.Post("/artifact-ready", h.HandleArtifactReady)
}

func (h *InternalAIWebhookHandler) HandleArtifactReady(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal webhook secret")
		return
	}

	var payload domain.AIArtifactReadyPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		h.logger.Error("failed to decode artifact ready payload", "error", err)
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "could not parse body")
		return
	}

	// Validate required fields
	if payload.TenantID == "" || payload.SessionID == "" || payload.ArtifactID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_FIELDS", "tenant_id, session_id and artifact_id are required")
		return
	}

	h.logger.Info("received internal artifact ready notification",
		"tenant_id", payload.TenantID,
		"session_id", payload.SessionID,
		"artifact_id", payload.ArtifactID,
		"type", payload.Type,
	)

	// In a real app, you might want to process this async if it takes long,
	// but DB updates are fast enough for synchronous processing.
	if err := h.assetUsecase.HandleAIArtifactReady(r.Context(), payload); err != nil {
		h.logger.Error("failed to handle AI artifact ready", "error", err)
		switch {
		case errors.Is(err, domain.ErrValidation):
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		case errors.Is(err, domain.ErrSessionNotFound):
			response.Error(w, r, http.StatusNotFound, "SESSION_NOT_FOUND", err.Error())
		case errors.Is(err, domain.ErrAIArtifactNotStored):
			response.Error(w, r, http.StatusFailedDependency, "AI_ARTIFACT_NOT_STORED", err.Error())
		case errors.Is(err, domain.ErrArtifactNotReady):
			response.Error(w, r, http.StatusConflict, "ARTIFACT_NOT_READY", err.Error())
		default:
			response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to attach artifact to session")
		}
		return
	}

	response.JSON(w, r, http.StatusAccepted, map[string]string{"status": "accepted"})
}

func (h *InternalAIWebhookHandler) authorized(r *http.Request) bool {
	if h.secret == "" {
		return true
	}
	got := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.secret)) == 1
}
