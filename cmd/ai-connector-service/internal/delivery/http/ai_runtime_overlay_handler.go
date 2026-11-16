package http

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

type overlayReader interface {
	Get(ctx context.Context, tenantID, sessionID string) usecase.OverlayView
}

// SetOverlay enables the order-code overlay read; without it the route answers "disabled", never an error.
func (h *AIRuntimeOperatorHandler) SetOverlay(o overlayReader) { h.overlay = o }

// Overlay is stream-service's poll behind the public overlay endpoint (shared media secret). It always answers 200:
// a failure upstream means "no code", so the live picture is never affected.
func (h *AIRuntimeOperatorHandler) Overlay(w http.ResponseWriter, r *http.Request) {
	view := usecase.OverlayView{}
	if h.overlay != nil {
		view = h.overlay.Get(r.Context(), strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID")))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, view)
}
