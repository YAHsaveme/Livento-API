package httpdelivery

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type BroadcastDestinationHandler struct {
	service        *usecase.BroadcastDestinationService
	jwtCfg         config.JWTConfig
	internalSecret string
}

func NewBroadcastDestinationHandler(
	service *usecase.BroadcastDestinationService,
	jwtCfg config.JWTConfig,
	internalSecret string,
) *BroadcastDestinationHandler {
	return &BroadcastDestinationHandler{
		service:        service,
		jwtCfg:         jwtCfg,
		internalSecret: strings.TrimSpace(internalSecret),
	}
}

func (h *BroadcastDestinationHandler) RegisterPublicRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.Get("/workspaces/{tenantID}/platforms/broadcast-destinations", h.List)
		r.With(middleware.RequireRole("owner", "admin")).Post("/workspaces/{tenantID}/platforms/broadcast-destinations", h.Create)
		r.With(middleware.RequireRole("owner", "admin")).Delete("/workspaces/{tenantID}/platforms/broadcast-destinations/{destinationID}", h.Disable)
	})
}

func (h *BroadcastDestinationHandler) RegisterInternalRoutes(r chi.Router) {
	r.Post("/broadcast-destinations/resolve", h.Resolve)
}

func (h *BroadcastDestinationHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req domain.CreateBroadcastDestinationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	item, err := h.service.Create(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		middleware.GetUserID(r.Context()),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, item)
}

func (h *BroadcastDestinationHandler) List(w http.ResponseWriter, r *http.Request) {
	items, err := h.service.List(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		r.URL.Query().Get("platform"),
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"destinations": items})
}

func (h *BroadcastDestinationHandler) Disable(w http.ResponseWriter, r *http.Request) {
	err := h.service.Disable(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		chi.URLParam(r, "destinationID"),
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *BroadcastDestinationHandler) Resolve(w http.ResponseWriter, r *http.Request) {
	if h.internalSecret == "" {
		response.Error(w, r, http.StatusServiceUnavailable, "INTERNAL_AUTH_NOT_CONFIGURED", "Internal destination resolver is not configured")
		return
	}
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if len(provided) != len(h.internalSecret) ||
		subtle.ConstantTimeCompare([]byte(provided), []byte(h.internalSecret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid internal service credential")
		return
	}

	var req domain.ResolveBroadcastDestinationsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	items, err := h.service.Resolve(r.Context(), req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"destinations": items})
}

func (h *BroadcastDestinationHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrUnsupportedPlatform):
		response.Error(w, r, http.StatusNotFound, "UNSUPPORTED_PLATFORM", err.Error())
	case errors.Is(err, domain.ErrBroadcastDestinationNotFound):
		response.Error(w, r, http.StatusNotFound, "DESTINATION_NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrBroadcastDestinationDisabled):
		response.Error(w, r, http.StatusConflict, "DESTINATION_DISABLED", err.Error())
	case errors.Is(err, domain.ErrBroadcastDestinationHostDenied):
		response.Error(w, r, http.StatusForbidden, "DESTINATION_HOST_DENIED", err.Error())
	case errors.Is(err, domain.ErrCredentialEncryption):
		response.Error(w, r, http.StatusServiceUnavailable, "CREDENTIAL_ENCRYPTION_UNAVAILABLE", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "BROADCAST_DESTINATION_ERROR", "Broadcast destination operation failed")
	}
}
