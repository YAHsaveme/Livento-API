package httpdelivery

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

// MediaHealthSource is the media join's read-only health view (P0-FB-020). It exists only when
// P0_MEDIA_JOIN_ENABLED is on.
type MediaHealthSource interface {
	MediaHealth(ctx context.Context, tenantID, sessionID, generation string) (*domain.MediaHealthView, error)
}

// SetMediaHealth wires the optional source. Without it the route answers 404 MEDIA_JOIN_DISABLED.
func (h *InternalAIRuntimeHandler) SetMediaHealth(source MediaHealthSource) { h.mediaHealth = source }

// MediaHealth serves the API failure supervisor's read: GET
// /sessions/{tenantID}/{sessionID}/media-health?generation=... under the same internal secret as
// the runtime callbacks. It carries no stream URL and no key, and changes nothing.
func (h *InternalAIRuntimeHandler) MediaHealth(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	if h.mediaHealth == nil {
		response.Error(w, r, http.StatusNotFound, "MEDIA_JOIN_DISABLED", "the media join is not enabled")
		return
	}
	tenantID, sessionID := strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID"))
	generation := strings.TrimSpace(r.URL.Query().Get("generation"))
	if tenantID == "" || sessionID == "" || generation == "" || len(generation) > 255 {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant, session and generation are required")
		return
	}
	view, err := h.mediaHealth.MediaHealth(r.Context(), tenantID, sessionID, generation)
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		response.JSON(w, r, http.StatusOK, view)
	case errors.Is(err, domain.ErrMediaSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "MEDIA_ROW_NOT_FOUND", "no media row for this generation")
	default:
		h.logger.Error("media health read failed", "stream_session_id", sessionID, "error_class", "read_failed")
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "media health could not be read")
	}
}
