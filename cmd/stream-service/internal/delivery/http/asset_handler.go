package httpdelivery

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type SessionAssetHandler struct {
	usecase domain.SessionAssetUsecase
	jwtCfg  config.JWTConfig
}

func NewSessionAssetHandler(usecase domain.SessionAssetUsecase, jwtCfg config.JWTConfig) *SessionAssetHandler {
	return &SessionAssetHandler{usecase: usecase, jwtCfg: jwtCfg}
}

func (h *SessionAssetHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		// AI-generated artifacts are persisted by ai-connector-service after
		// signed AI Runtime webhooks; stream-service only reads and attaches them.
		r.Get("/generation-artifacts/{artifactID}", h.GetArtifact)
		r.Get("/generation-jobs/{jobID}/artifacts", h.ListArtifactsByJob)
	})

	// Mounted on its own full path: the StreamHandler owns /workspaces/{tenantID}/streams/*, so a
	// nested route under the tenant mount above is never reached (404 from the router).
	r.Route("/workspaces/{tenantID}/streams/{sessionID}/assets", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		r.Get("/", h.ListSessionAssets)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRole("owner", "admin"))
			r.Post("/", h.AttachAsset)
			r.Post("/bulk", h.BulkAttachAssets)
			r.Patch("/{attachmentID}", h.UpdateSessionAsset)
			r.Delete("/{attachmentID}", h.DetachSessionAsset)
		})
	})
}

func (h *SessionAssetHandler) GetArtifact(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	artifact, err := h.usecase.GetArtifact(r.Context(), tenantID, chi.URLParam(r, "artifactID"))
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, artifact)
}

func (h *SessionAssetHandler) ListArtifactsByJob(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	artifacts, err := h.usecase.ListArtifactsByJob(r.Context(), tenantID, chi.URLParam(r, "jobID"))
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"artifacts": artifacts})
}

func (h *SessionAssetHandler) AttachAsset(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.AttachAssetRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	attachment, err := h.usecase.AttachAsset(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, attachment)
}

func (h *SessionAssetHandler) BulkAttachAssets(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.BulkAttachAssetsRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	attachments, err := h.usecase.BulkAttachAssets(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, map[string]any{"assets": attachments})
}

func (h *SessionAssetHandler) ListSessionAssets(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	assets, err := h.usecase.ListSessionAssets(r.Context(), tenantID, chi.URLParam(r, "sessionID"))
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"assets": assets})
}

func (h *SessionAssetHandler) UpdateSessionAsset(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.UpdateSessionAssetRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	attachment, err := h.usecase.UpdateSessionAsset(
		r.Context(),
		tenantID,
		chi.URLParam(r, "sessionID"),
		chi.URLParam(r, "attachmentID"),
		actorID,
		req,
	)
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, attachment)
}

func (h *SessionAssetHandler) DetachSessionAsset(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	err := h.usecase.DetachSessionAsset(
		r.Context(),
		tenantID,
		chi.URLParam(r, "sessionID"),
		chi.URLParam(r, "attachmentID"),
		actorID,
	)
	if err != nil {
		h.handleAssetError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *SessionAssetHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tenantID := chi.URLParam(r, "tenantID")
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return "", "", false
	}
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Missing tenant id")
		return "", "", false
	}
	return tenantID, actorID, true
}

func (h *SessionAssetHandler) handleAssetError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrArtifactNotFound), errors.Is(err, domain.ErrAttachmentNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrInvalidStatus):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrArtifactNotReady):
		response.Error(w, r, http.StatusConflict, "ARTIFACT_NOT_READY", err.Error())
	case errors.Is(err, domain.ErrDuplicateAttachment):
		response.Error(w, r, http.StatusConflict, "DUPLICATE_ATTACHMENT", err.Error())
	case errors.Is(err, domain.ErrSessionNotEditable):
		response.Error(w, r, http.StatusConflict, "SESSION_NOT_EDITABLE", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "An unexpected error occurred")
	}
}
