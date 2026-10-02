package http

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

type LiveAvatarHandler struct {
	control domain.LiveAvatarControlUsecase
}

func NewLiveAvatarHandler(control domain.LiveAvatarControlUsecase) *LiveAvatarHandler {
	return &LiveAvatarHandler{control: control}
}

func (h *LiveAvatarHandler) RegisterRoutes(r chi.Router) {
	r.Get("/health", h.Health)
	r.Route("/sessions/{sessionID}", func(r chi.Router) {
		r.Get("/", h.GetSession)
		r.Get("/media", h.Media)
		r.With(requireAIRuntimeOperator).Post("/start", h.Start)
		r.With(requireAIRuntimeOperator).Post("/speak", h.Speak)
		r.With(requireAIRuntimeOperator).Post("/chat", h.Chat)
		r.With(requireAIRuntimeOperator).Post("/interrupt", h.Interrupt)
		r.With(requireAIRuntimeOperator).Post("/listening/start", h.StartListening)
		r.With(requireAIRuntimeOperator).Post("/listening/stop", h.StopListening)
		r.With(requireAIRuntimeOperator).Post("/stop", h.Stop)
	})
}

func (h *LiveAvatarHandler) Health(w http.ResponseWriter, r *http.Request) {
	response.JSON(w, r, http.StatusOK, h.control.Health(r.Context()))
}

func (h *LiveAvatarHandler) Start(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.StartLiveAvatarSessionRequest
	if err := decodeRuntimeJSON(r, &req, true); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.StartSession(
		r.Context(),
		tenantID,
		sessionID,
		actorID,
		strings.TrimSpace(r.Header.Get("Idempotency-Key")),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	response.JSON(w, r, status, result)
}

func (h *LiveAvatarHandler) GetSession(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.GetSession(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *LiveAvatarHandler) Media(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.Media(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *LiveAvatarHandler) Speak(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.LiveAvatarSpeakRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Speak(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *LiveAvatarHandler) Chat(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.LiveAvatarChatRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Chat(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *LiveAvatarHandler) Interrupt(w http.ResponseWriter, r *http.Request) {
	h.runCommand(w, r, h.control.Interrupt)
}

func (h *LiveAvatarHandler) StartListening(w http.ResponseWriter, r *http.Request) {
	h.runCommand(w, r, h.control.StartListening)
}

func (h *LiveAvatarHandler) StopListening(w http.ResponseWriter, r *http.Request) {
	h.runCommand(w, r, h.control.StopListening)
}

func (h *LiveAvatarHandler) Stop(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.Stop(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *LiveAvatarHandler) runCommand(
	w http.ResponseWriter,
	r *http.Request,
	command func(context.Context, string, string) error,
) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if err := command(r.Context(), tenantID, sessionID); err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (h *LiveAvatarHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var providerErr *usecase.LiveAvatarProviderError
	switch {
	case errors.Is(err, domain.ErrDirectInputDisabled):
		response.Error(w, r, http.StatusConflict, "DIRECT_INPUT_DISABLED", "P0 sessions accept viewer input only through the moderated approved path")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
	case errors.Is(err, domain.ErrLiveAvatarDisabled):
		response.Error(w, r, http.StatusServiceUnavailable, "LIVEAVATAR_DISABLED", "LiveAvatar integration is disabled")
	case errors.Is(err, domain.ErrLiveAvatarNotConfigured):
		response.Error(w, r, http.StatusServiceUnavailable, "LIVEAVATAR_NOT_CONFIGURED", err.Error())
	case errors.Is(err, domain.ErrLiveAvatarSessionNotFound),
		errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "LIVEAVATAR_SESSION_NOT_FOUND", "LiveAvatar session was not found")
	case errors.Is(err, domain.ErrLiveAvatarSessionConflict):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key or stream session conflicts with another request")
	case errors.Is(err, domain.ErrAIRuntimeOperationPending):
		response.Error(w, r, http.StatusConflict, "LIVEAVATAR_OPERATION_PENDING", err.Error())
	case errors.Is(err, domain.ErrLiveAvatarInvalidTransition):
		response.Error(w, r, http.StatusConflict, "LIVEAVATAR_INVALID_STATE", err.Error())
	case errors.Is(err, domain.ErrLiveAvatarTransportMissing):
		response.Error(w, r, http.StatusConflict, "LIVEAVATAR_TRANSPORT_UNAVAILABLE", "LiveAvatar transport is unavailable on this connector instance")
	case errors.Is(err, domain.ErrLiveAvatarAudioFormat):
		response.Error(w, r, http.StatusUnprocessableEntity, "LIVEAVATAR_AUDIO_FORMAT", err.Error())
	case errors.Is(err, domain.ErrTTSVoiceProfileNotFound):
		response.Error(w, r, http.StatusNotFound, "VOICE_PROFILE_NOT_FOUND", "Voice profile was not found")
	case errors.Is(err, domain.ErrTTSVoiceProviderUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "VOICE_PROVIDER_UNAVAILABLE", "Voice profile routing is unavailable")
	case errors.As(err, &providerErr):
		status := providerErr.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		response.Error(w, r, status, "LIVEAVATAR_UPSTREAM_ERROR", "LiveAvatar provider rejected the request")
	default:
		response.Error(w, r, http.StatusBadGateway, "LIVEAVATAR_OPERATION_FAILED", "LiveAvatar operation failed")
	}
}
