package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type StreamHandler struct {
	usecase domain.StreamUsecase
	jwtCfg  config.JWTConfig
	history domain.HistoryRepository
}

func NewStreamHandler(usecase domain.StreamUsecase, jwtCfg config.JWTConfig) *StreamHandler {
	return &StreamHandler{
		usecase: usecase,
		jwtCfg:  jwtCfg,
	}
}

func (h *StreamHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/streams", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		r.With(middleware.RequireRole("owner", "admin")).Post("/", h.CreateSession)
		r.Get("/", h.ListSessions)
		if h.history != nil {
			r.Get("/history", h.ListHistory) // static segment: matched before /{sessionID}
		}

		r.Route("/{sessionID}", func(r chi.Router) {
			r.Get("/", h.GetSession)
			r.Get("/events", h.ListSessionEvents)
			r.Get("/readiness", h.GetSessionReadiness)
			r.Get("/cast", h.ListSessionCast)
			// Editing and configuration stay with owner/admin.
			r.Group(func(r chi.Router) {
				r.Use(middleware.RequireRole("owner", "admin"))
				r.Patch("/", h.UpdateSession)
				r.Post("/duplicate", h.DuplicateSession)
				r.Put("/cast", h.ReplaceSessionCast)
				r.Post("/schedule", h.ScheduleSession)
				r.Post("/complete", h.CompleteSession)
				r.Post("/cancel", h.CancelSession)
				r.Post("/fail", h.FailSession)
			})
			// Operating a live session is also allowed for operators.
			r.Group(func(r chi.Router) {
				r.Use(middleware.RequireRole("owner", "admin", "operator"))
				r.Post("/start", h.StartSession)
				r.Post("/ready", h.MarkReady)
				r.Post("/go-live", h.GoLive)
				r.Post("/pause", h.PauseSession)
				r.Post("/resume", h.ResumeSession)
				r.Post("/stop", h.RequestStopSession)
				r.Post("/emergency-stop", h.EmergencyStop)
			})
		})
	})
}

func (h *StreamHandler) DuplicateSession(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.DuplicateSessionRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	session, err := h.usecase.DuplicateSession(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, session)
}

func (h *StreamHandler) CreateSession(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.CreateSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))

	session, err := h.usecase.CreateSession(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, session)
}

func (h *StreamHandler) ListSessions(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	filter := domain.ListSessionsFilter{
		TenantID: tenantID,
		Status:   domain.StreamStatus(r.URL.Query().Get("status")),
		Limit:    parseIntQuery(r, "limit", 50),
		Offset:   parseIntQuery(r, "offset", 0),
	}

	if from, ok := parseTimeQuery(w, r, "from"); !ok {
		return
	} else {
		filter.From = from
	}
	if to, ok := parseTimeQuery(w, r, "to"); !ok {
		return
	} else {
		filter.To = to
	}

	sessions, err := h.usecase.ListSessions(r.Context(), filter)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, sessions)
}

func (h *StreamHandler) GetSession(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	session, err := h.usecase.GetSession(r.Context(), tenantID, chi.URLParam(r, "sessionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *StreamHandler) GetSessionReadiness(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	view, err := h.usecase.GetSessionReadiness(r.Context(), tenantID, chi.URLParam(r, "sessionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, view)
}

func (h *StreamHandler) UpdateSession(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.UpdateSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	session, err := h.usecase.UpdateSession(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *StreamHandler) ScheduleSession(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.ScheduleSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	session, err := h.usecase.ScheduleSession(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *StreamHandler) StartSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.StartSession, http.StatusAccepted)
}

func (h *StreamHandler) MarkReady(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.MarkReady, http.StatusOK)
}

func (h *StreamHandler) GoLive(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.GoLive, http.StatusOK)
}

func (h *StreamHandler) PauseSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.PauseSession, http.StatusOK)
}

func (h *StreamHandler) ResumeSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.ResumeSession, http.StatusOK)
}

func (h *StreamHandler) RequestStopSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.RequestStopSession, http.StatusAccepted)
}

func (h *StreamHandler) CompleteSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.CompleteSession, http.StatusOK)
}

func (h *StreamHandler) CancelSession(w http.ResponseWriter, r *http.Request) {
	h.transition(w, r, h.usecase.CancelSession, http.StatusOK)
}

func (h *StreamHandler) FailSession(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.FailSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	session, err := h.usecase.FailSession(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *StreamHandler) EmergencyStop(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.EmergencyStopSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	session, err := h.usecase.EmergencyStop(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *StreamHandler) ListSessionEvents(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	events, err := h.usecase.ListSessionEvents(r.Context(), tenantID, chi.URLParam(r, "sessionID"), parseIntQuery(r, "limit", 100))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, events)
}

func (h *StreamHandler) ListSessionCast(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	members, err := h.usecase.ListSessionCast(r.Context(), tenantID, chi.URLParam(r, "sessionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"members": members})
}

func (h *StreamHandler) ReplaceSessionCast(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.ReplaceSessionCastRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	session, err := h.usecase.ReplaceSessionCast(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

type transitionFunc func(context.Context, string, string, string, domain.TransitionRequest) (*domain.StreamSession, error)

func (h *StreamHandler) transition(w http.ResponseWriter, r *http.Request, fn transitionFunc, status int) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.TransitionRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	session, err := fn(r.Context(), tenantID, chi.URLParam(r, "sessionID"), actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, status, session)
}

func (h *StreamHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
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

func (h *StreamHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrInvalidStatus):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrFacebookLiveBindingRequired):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_BINDING_REQUIRED", err.Error())
	case errors.Is(err, domain.ErrFacebookLiveBindingBusy):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_BINDING_BUSY", err.Error())
	case errors.Is(err, domain.ErrMediaCapabilityRequired):
		response.Error(w, r, http.StatusConflict, "MEDIA_CAPABILITY_REQUIRED", err.Error())
	case errors.Is(err, domain.ErrReadinessEvidenceRequired):
		response.Error(w, r, http.StatusConflict, "READINESS_EVIDENCE_REQUIRED", err.Error())
	case errors.Is(err, domain.ErrInvalidStatusTransition), errors.Is(err, domain.ErrTerminalSession):
		response.Error(w, r, http.StatusConflict, "INVALID_TRANSITION", err.Error())
	case errors.Is(err, domain.ErrIdempotencyConflict):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with another create request")
	case errors.Is(err, domain.ErrPlatformBindingDenied):
		response.Error(w, r, http.StatusForbidden, "PLATFORM_BINDING_FORBIDDEN", "The selected platform connection and Page are not permitted for this workspace")
	case errors.Is(err, domain.ErrLiveCreditInsufficient):
		response.Error(w, r, http.StatusConflict, "ENTITLEMENT_EXHAUSTED", "Not enough live minutes to go live")
	case errors.Is(err, domain.ErrLiveCreditUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "LIVE_CREDIT_UNAVAILABLE", "Live minutes could not be checked, try again shortly")
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "An unexpected error occurred")
	}
}

func decodeJSON(r *http.Request, dst any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	err := decodeJSON(r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func parseIntQuery(r *http.Request, key string, fallback int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

func parseTimeQuery(w http.ResponseWriter, r *http.Request, key string) (*time.Time, bool) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return nil, true
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", key+" must be RFC3339")
		return nil, false
	}
	value = value.UTC()
	return &value, true
}
