package http

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// AIRuntimeOperatorHandler exposes provider-wide engine/admin controls only on
// an internal route protected by a dedicated Livento shared secret.
type AIRuntimeOperatorHandler struct {
	provider    usecase.AIRuntimeProviderClient
	control     domain.AIRuntimeControlUsecase
	secret      string
	mediaSecret string
	overlay     overlayReader
}

func NewAIRuntimeOperatorHandler(provider usecase.AIRuntimeProviderClient, control domain.AIRuntimeControlUsecase, secret, mediaSecret string) *AIRuntimeOperatorHandler {
	return &AIRuntimeOperatorHandler{
		provider: provider, control: control,
		secret: strings.TrimSpace(secret), mediaSecret: strings.TrimSpace(mediaSecret),
	}
}

func (h *AIRuntimeOperatorHandler) RegisterRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(h.authorize)
		r.Get("/engines", h.EngineStatus)
		r.Post("/engines/llm", h.SwapLLM)
		r.Post("/engines/tts", h.SwapTTS)
		r.Post("/engines/tts/preset", h.ApplyTTSPreset)
		r.Get("/config", h.AdminConfig)
		r.Get("/health", h.AdminHealth)
	})
	r.With(h.authorizeMedia).Get("/sessions/{tenantID}/{sessionID}/media-sources", h.MediaSources)
	r.With(h.authorizeMedia).Get("/sessions/{tenantID}/{sessionID}/overlay", h.Overlay)
	h.registerMediaEvidenceRoutes(r)
	r.With(h.authorizeMedia).Post("/sessions/{tenantID}/{sessionID}/execution-probe", h.ExecutionProbe)
}

type executionProber interface {
	ProbeExecution(ctx context.Context, tenantID, streamSessionID string) (string, error)
}

// ExecutionProbe is stream-service's end-time liveness check (shared secret).
// It answers alive, dead, unreachable or unknown from a fresh detached Runtime read.
func (h *AIRuntimeOperatorHandler) ExecutionProbe(w http.ResponseWriter, r *http.Request) {
	prober, ok := h.control.(executionProber)
	if !ok {
		response.Error(w, r, http.StatusServiceUnavailable, "AI_RUNTIME_CONTROL_DISABLED", "AI runtime control is not configured")
		return
	}
	state, err := prober.ProbeExecution(
		r.Context(),
		strings.TrimSpace(chi.URLParam(r, "tenantID")),
		strings.TrimSpace(chi.URLParam(r, "sessionID")),
	)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		state, err = "unreachable", nil // no Runtime session row: nothing can accept a command
	}
	if err != nil {
		response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_PROBE_FAILED", "AI runtime probe failed")
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]string{"state": state})
}

func (h *AIRuntimeOperatorHandler) MediaSources(w http.ResponseWriter, r *http.Request) {
	if h.control == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "AI_RUNTIME_CONTROL_DISABLED", "AI runtime control is not configured")
		return
	}
	result, err := h.control.MintMediaSources(
		r.Context(),
		strings.TrimSpace(chi.URLParam(r, "tenantID")),
		strings.TrimSpace(chi.URLParam(r, "sessionID")),
	)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
			response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_SESSION_NOT_FOUND", "AI runtime session was not found")
		case errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
			response.Error(w, r, http.StatusConflict, "AI_RUNTIME_INVALID_STATE", "AI runtime session is not active")
		default:
			response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_MEDIA_UNAVAILABLE", "AI runtime media sources are unavailable")
		}
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeOperatorHandler) authorizeMedia(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.mediaSecret == "" {
			response.Error(w, r, http.StatusServiceUnavailable, "MEDIA_API_DISABLED", "AI runtime media API is not configured")
			return
		}
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(h.mediaSecret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *AIRuntimeOperatorHandler) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.secret == "" {
			response.Error(w, r, http.StatusServiceUnavailable, "OPERATOR_API_DISABLED", "AI runtime operator API is not configured")
			return
		}
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *AIRuntimeOperatorHandler) EngineStatus(w http.ResponseWriter, r *http.Request) {
	result, err := h.provider.EngineStatus(r.Context())
	h.write(w, r, http.StatusOK, result, err)
}

func (h *AIRuntimeOperatorHandler) SwapLLM(w http.ResponseWriter, r *http.Request) {
	h.proxyMutation(w, r, h.provider.SwapLLM)
}

func (h *AIRuntimeOperatorHandler) SwapTTS(w http.ResponseWriter, r *http.Request) {
	h.proxyMutation(w, r, h.provider.SwapTTS)
}

func (h *AIRuntimeOperatorHandler) ApplyTTSPreset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PresetID string `json:"preset_id"`
	}
	if err := decodeRuntimeJSON(r, &req, false); err != nil || strings.TrimSpace(req.PresetID) == "" {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "preset_id is required")
		return
	}
	result, err := h.provider.ApplyTTSPreset(r.Context(), strings.TrimSpace(req.PresetID))
	h.write(w, r, http.StatusOK, result, err)
}

func (h *AIRuntimeOperatorHandler) AdminConfig(w http.ResponseWriter, r *http.Request) {
	result, err := h.provider.AdminConfig(r.Context())
	h.write(w, r, http.StatusOK, result, err)
}

func (h *AIRuntimeOperatorHandler) AdminHealth(w http.ResponseWriter, r *http.Request) {
	result, err := h.provider.AdminHealth(r.Context())
	status := http.StatusOK
	if err == nil && !result.OK {
		status = http.StatusServiceUnavailable
	}
	h.write(w, r, status, result, err)
}

func (h *AIRuntimeOperatorHandler) proxyMutation(
	w http.ResponseWriter,
	r *http.Request,
	call func(context.Context, map[string]any) (map[string]any, error),
) {
	var req map[string]any
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	result, err := call(r.Context(), req)
	h.write(w, r, http.StatusOK, result, err)
}

func (h *AIRuntimeOperatorHandler) write(w http.ResponseWriter, r *http.Request, status int, result any, err error) {
	if err == nil {
		response.JSON(w, r, status, result)
		return
	}
	if runtimeErr, ok := err.(*usecase.AIRuntimeHTTPError); ok {
		response.Error(w, r, runtimeErr.StatusCode, "AI_RUNTIME_UPSTREAM_ERROR", runtimeErr.Detail)
		return
	}
	response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_UPSTREAM_ERROR", "AI runtime operator request failed")
}
