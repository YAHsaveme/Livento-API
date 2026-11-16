package httpdelivery

import (
	"encoding/json"
	"errors"
	"github.com/livento/livento/pkg/safeerr"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type LiveKitRuntimeHandler struct {
	usecase domain.LiveKitRuntimeUsecase
	jwtCfg  config.JWTConfig
}

func NewLiveKitRuntimeHandler(usecase domain.LiveKitRuntimeUsecase, jwtCfg config.JWTConfig) *LiveKitRuntimeHandler {
	return &LiveKitRuntimeHandler{usecase: usecase, jwtCfg: jwtCfg}
}

func (h *LiveKitRuntimeHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/streams/{sessionID}/livekit", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		r.With(middleware.RequireRole("owner", "admin")).Post("/room", h.EnsureRoom)
		r.With(middleware.RequireRole("owner", "admin")).Post("/tokens", h.CreateToken)
		r.With(middleware.RequireRole("owner", "admin")).Post("/browser-source", h.CreateOBSBrowserSource)
		r.With(middleware.RequireRole("owner", "admin")).Post("/egress", h.StartEgress)
		r.Get("/egress", h.ListEgress)
		r.With(middleware.RequireRole("owner", "admin")).Post("/egress/{egressID}/stop", h.StopEgress)
		r.With(middleware.RequireRole("owner", "admin")).Patch("/egress/{egressID}/streams", h.UpdateEgressStream)
	})
}

func (h *LiveKitRuntimeHandler) CreateOBSBrowserSource(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	source, err := h.usecase.CreateOBSBrowserSource(r.Context(), tenantID, sessionID, actorID)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")
	response.JSON(w, r, http.StatusCreated, source)
}

// RegisterPublicRoutes exposes only short-lived, HMAC-authorized composition
// manifests to the isolated LiveKit Egress renderer. It intentionally does not
// accept a workspace ID or normal browser JWT.
func (h *LiveKitRuntimeHandler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/studio-layout/{token}", h.GetStudioLayoutManifest)
	r.Get("/studio-layout/{token}/overlay", h.GetStudioOverlay)
}

func (h *LiveKitRuntimeHandler) GetStudioLayoutManifest(w http.ResponseWriter, r *http.Request) {
	manifest, err := h.usecase.GetStudioLayoutManifest(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		if errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
			response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Studio layout not found")
			return
		}
		h.handleLiveKitError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, manifest)
}

func (h *LiveKitRuntimeHandler) EnsureRoom(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.LiveKitRoomRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	room, err := h.usecase.EnsureRoom(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, room)
}

func (h *LiveKitRuntimeHandler) CreateToken(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.LiveKitTokenRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	token, err := h.usecase.CreateToken(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, token)
}

func (h *LiveKitRuntimeHandler) StartEgress(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.LiveKitStartEgressRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	egress, err := h.usecase.StartEgress(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, egress)
}

func (h *LiveKitRuntimeHandler) ListEgress(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	activeOnly, _ := strconv.ParseBool(r.URL.Query().Get("active"))

	items, err := h.usecase.ListEgress(r.Context(), tenantID, sessionID, activeOnly)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"egress": items})
}

func (h *LiveKitRuntimeHandler) StopEgress(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	egress, err := h.usecase.StopEgress(r.Context(), tenantID, sessionID, actorID, chi.URLParam(r, "egressID"))
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, egress)
}

func (h *LiveKitRuntimeHandler) UpdateEgressStream(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.LiveKitUpdateStreamRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	egress, err := h.usecase.UpdateEgressStream(r.Context(), tenantID, sessionID, actorID, chi.URLParam(r, "egressID"), req)
	if err != nil {
		h.handleLiveKitError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, egress)
}

func (h *LiveKitRuntimeHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
	tenantID := chi.URLParam(r, "tenantID")
	sessionID := chi.URLParam(r, "sessionID")
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return "", "", "", false
	}
	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Missing tenant id or session id")
		return "", "", "", false
	}
	return tenantID, sessionID, actorID, true
}

// handleLiveKitError answers with a status, a stable code and a message that never carries free
// provider text: the sentinel's own fixed text for provider-facing failures (plus the stable class),
// and the redacted error text only for Livento-authored validation and state errors.
func (h *LiveKitRuntimeHandler) handleLiveKitError(w http.ResponseWriter, r *http.Request, err error) {
	class := providerClass(err)
	switch {
	case errors.Is(err, domain.ErrMediaRuntimeUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "MEDIA_RUNTIME_UNAVAILABLE", domain.ErrMediaRuntimeUnavailable.Error()+": "+class)
	case errors.Is(err, domain.ErrDirectOutputSecretsDisabled):
		response.Error(w, r, http.StatusForbidden, "DIRECT_OUTPUT_SECRETS_DISABLED", domain.ErrDirectOutputSecretsDisabled.Error())
	case errors.Is(err, domain.ErrServerOrchestratedEgress):
		response.Error(w, r, http.StatusConflict, "SERVER_ORCHESTRATED_EGRESS", domain.ErrServerOrchestratedEgress.Error())
	case errors.Is(err, domain.ErrBroadcastDestinationUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "BROADCAST_DESTINATION_UNAVAILABLE", domain.ErrBroadcastDestinationUnavailable.Error()+": "+class)
	case errors.Is(err, domain.ErrRecordingStorageUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "RECORDING_STORAGE_UNAVAILABLE", domain.ErrRecordingStorageUnavailable.Error()+": "+class)
	case errors.Is(err, domain.ErrStudioLayoutUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "STUDIO_LAYOUT_UNAVAILABLE", domain.ErrStudioLayoutUnavailable.Error()+": "+class)
	case errors.Is(err, domain.ErrSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", domain.ErrSessionNotFound.Error())
	case errors.Is(err, domain.ErrEgressStopFailed):
		response.Error(w, r, http.StatusBadGateway, "EGRESS_STOP_FAILED", domain.ErrEgressStopFailed.Error()+": "+class)
	case errors.Is(err, domain.ErrEgressNotFound):
		response.Error(w, r, http.StatusNotFound, "EGRESS_NOT_FOUND", domain.ErrEgressNotFound.Error())
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrInvalidStatus):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", safeerr.Detail(err))
	case errors.Is(err, domain.ErrInvalidStatusTransition), errors.Is(err, domain.ErrTerminalSession):
		response.Error(w, r, http.StatusConflict, "INVALID_TRANSITION", safeerr.Detail(err))
	default:
		response.Error(w, r, http.StatusInternalServerError, "LIVEKIT_ERROR", "livekit request failed: "+class)
	}
}

// providerClass is the stable class of err (never any of its text).
func providerClass(err error) string {
	c := safeerr.ClassOfText(err.Error())
	if c == "" {
		return "unknown"
	}
	return c
}

// GetStudioOverlay answers the egress page's order-code poll with the bare contract object. A bad, expired or
// wrong-scope token is a plain 404; the body never says which.
func (h *LiveKitRuntimeHandler) GetStudioOverlay(w http.ResponseWriter, r *http.Request) {
	overlay, err := h.usecase.GetStudioOverlay(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Studio layout not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(overlay)
}
