package http

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

const defaultTTSVoiceUploadBytes = 1 << 20

type TTSVoiceProfileHandler struct {
	profiles       domain.TTSVoiceProfileUsecase
	maxUploadBytes int64
}

func NewTTSVoiceProfileHandler(
	profiles domain.TTSVoiceProfileUsecase,
	maxUploadBytes int64,
) *TTSVoiceProfileHandler {
	if maxUploadBytes <= 0 || maxUploadBytes > defaultTTSVoiceUploadBytes {
		maxUploadBytes = defaultTTSVoiceUploadBytes
	}
	return &TTSVoiceProfileHandler{profiles: profiles, maxUploadBytes: maxUploadBytes}
}

func (h *TTSVoiceProfileHandler) RegisterRoutes(r chi.Router) {
	r.Route("/voice-profiles", func(r chi.Router) {
		r.Get("/", h.List)
		r.With(requireAIRuntimeOperator).Post("/", h.Create)
		r.With(requireAIRuntimeOperator).Delete("/{voiceProfileID}", h.Delete)
	})
}

func (h *TTSVoiceProfileHandler) Create(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := ttsVoiceIdentity(w, r)
	if !ok {
		return
	}
	preset, err := parseOptionalBool(r.URL.Query().Get("preset"))
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "preset must be true or false")
		return
	}
	referenceWAV, err := h.readReferenceWAV(r, preset)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	profile, replayed, err := h.profiles.Create(
		r.Context(),
		tenantID,
		actorID,
		strings.TrimSpace(r.Header.Get("Idempotency-Key")),
		domain.CreateTTSVoiceProfileRequest{
			DisplayName:  r.URL.Query().Get("display_name"),
			Style:        r.URL.Query().Get("style"),
			Preset:       preset,
			ReferenceWAV: referenceWAV,
		},
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	response.JSON(w, r, status, map[string]any{
		"profile":  profile,
		"replayed": replayed,
	})
}

func (h *TTSVoiceProfileHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := ttsVoiceIdentity(w, r)
	if !ok {
		return
	}
	profiles, err := h.profiles.List(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"profiles": profiles})
}

func (h *TTSVoiceProfileHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := ttsVoiceIdentity(w, r)
	if !ok {
		return
	}
	profileID := strings.TrimSpace(chi.URLParam(r, "voiceProfileID"))
	if profileID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "voice profile id is required")
		return
	}
	if err := h.profiles.Delete(r.Context(), tenantID, profileID); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *TTSVoiceProfileHandler) readReferenceWAV(r *http.Request, preset bool) ([]byte, error) {
	if !preset {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || (mediaType != "audio/wav" && mediaType != "audio/x-wav") {
			return nil, domain.ErrTTSVoiceReferenceInvalid
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, h.maxUploadBytes+1))
	if err != nil {
		return nil, domain.ErrTTSVoiceReferenceInvalid
	}
	if int64(len(body)) > h.maxUploadBytes {
		return nil, domain.ErrTTSVoiceReferenceTooLarge
	}
	if preset && len(body) != 0 {
		return nil, fmtValidation("preset profiles must not include reference audio")
	}
	return body, nil
}

func (h *TTSVoiceProfileHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var providerErr *usecase.TTSVoiceProviderError
	switch {
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
	case errors.Is(err, domain.ErrTTSVoiceReferenceTooLarge):
		response.Error(w, r, http.StatusRequestEntityTooLarge, "VOICE_REFERENCE_TOO_LARGE", err.Error())
	case errors.Is(err, domain.ErrTTSVoiceReferenceInvalid):
		response.Error(w, r, http.StatusUnprocessableEntity, "VOICE_REFERENCE_INVALID", err.Error())
	case errors.Is(err, domain.ErrTTSVoiceProfileQuota):
		response.Error(w, r, http.StatusForbidden, "VOICE_PROFILE_QUOTA_EXCEEDED", err.Error())
	case errors.Is(err, domain.ErrTTSVoiceProfileNotFound):
		response.Error(w, r, http.StatusNotFound, "VOICE_PROFILE_NOT_FOUND", "Voice profile was not found")
	case errors.Is(err, domain.ErrTTSVoiceProfileConflict):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key conflicts with another voice request")
	case errors.Is(err, domain.ErrTTSVoiceProfilePending):
		response.Error(w, r, http.StatusConflict, "VOICE_PROFILE_PENDING", "Voice profile creation is still pending")
	case errors.Is(err, domain.ErrTTSVoiceProviderUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "VOICE_PROVIDER_UNAVAILABLE", "Voice profile provider is unavailable")
	case errors.As(err, &providerErr):
		response.Error(w, r, http.StatusBadGateway, "VOICE_PROVIDER_REJECTED", "Voice profile provider rejected the request")
	default:
		response.Error(w, r, http.StatusInternalServerError, "VOICE_PROFILE_OPERATION_FAILED", "Voice profile operation failed")
	}
}

func ttsVoiceIdentity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tenantID := strings.TrimSpace(middleware.GetTenantID(r.Context()))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if tenantID == "" {
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "workspace context is required")
		return "", "", false
	}
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return "", "", false
	}
	return tenantID, actorID, true
}

func parseOptionalBool(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	return strconv.ParseBool(raw)
}

func fmtValidation(message string) error {
	return errors.Join(domain.ErrValidation, errors.New(message))
}
