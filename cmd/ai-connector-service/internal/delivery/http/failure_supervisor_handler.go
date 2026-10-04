package http

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// SupervisorHealthSource is the supervisor's counter snapshot.
type SupervisorHealthSource interface {
	Health() usecase.SupervisorHealth
}

// FailureSupervisorHandler serves the secret-gated health counters (P0-FB-020 D10). It fails
// closed: with no source or no secret every call is rejected before anything is read.
type FailureSupervisorHandler struct {
	source SupervisorHealthSource
	secret string
}

func NewFailureSupervisorHandler(source SupervisorHealthSource, secret string) *FailureSupervisorHandler {
	return &FailureSupervisorHandler{source: source, secret: strings.TrimSpace(secret)}
}

func (h *FailureSupervisorHandler) RegisterRoutes(r chi.Router) {
	r.Get("/health", h.Health)
}

func (h *FailureSupervisorHandler) Health(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.source == nil || h.secret == "" {
		response.Error(w, r, http.StatusServiceUnavailable, "FAILURE_SUPERVISOR_DISABLED", "the failure supervisor is not enabled")
		return
	}
	provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response.JSON(w, r, http.StatusOK, h.source.Health())
}
