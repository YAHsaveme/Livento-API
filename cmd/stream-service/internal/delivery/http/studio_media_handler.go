package httpdelivery

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type StudioMediaHandler struct {
	usecase domain.StudioMediaUsecase
	jwtCfg  config.JWTConfig
}

func NewStudioMediaHandler(usecase domain.StudioMediaUsecase, jwtCfg config.JWTConfig) *StudioMediaHandler {
	return &StudioMediaHandler{usecase: usecase, jwtCfg: jwtCfg}
}

func (h *StudioMediaHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/studio-media", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.Get("/library", h.ListLibrary)
		r.With(middleware.RequireRole("owner", "admin")).Post("/uploads", h.CreateUpload)
		r.With(middleware.RequireRole("owner", "admin")).Post("/uploads/{artifactID}/complete", h.CompleteUpload)
	})
}

func (h *StudioMediaHandler) ListLibrary(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.usecase.ListLibrary(r.Context(), chi.URLParam(r, "tenantID"), limit)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"items": items})
}

func (h *StudioMediaHandler) CreateUpload(w http.ResponseWriter, r *http.Request) {
	var req domain.CreateStudioMediaUploadRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "Request body must be valid JSON")
		return
	}
	ticket, err := h.usecase.CreateUpload(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		middleware.GetUserID(r.Context()),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, ticket)
}

func (h *StudioMediaHandler) CompleteUpload(w http.ResponseWriter, r *http.Request) {
	var req domain.CompleteStudioMediaUploadRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "Request body must be valid JSON")
		return
	}
	artifact, err := h.usecase.CompleteUpload(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		chi.URLParam(r, "artifactID"),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, artifact)
}

func (h *StudioMediaHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrMediaUploadDisabled):
		response.Error(w, r, http.StatusServiceUnavailable, "STUDIO_MEDIA_DISABLED", "Studio media storage is not configured")
	case errors.Is(err, domain.ErrMediaUploadInvalid), errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "STUDIO_MEDIA_INVALID", err.Error())
	case errors.Is(err, domain.ErrArtifactNotFound):
		response.Error(w, r, http.StatusNotFound, "MEDIA_NOT_FOUND", "Studio media item was not found")
	default:
		response.Error(w, r, http.StatusInternalServerError, "STUDIO_MEDIA_ERROR", "Studio media operation failed")
	}
}
