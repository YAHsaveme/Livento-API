package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type AIRuntimeHandler struct {
	control             domain.AIRuntimeControlUsecase
	avatars             domain.AIRuntimeAvatarUsecase
	avatarCatalog       domain.AvatarCatalogUsecase
	ttsVoices           domain.TTSVoiceUsecase
	ttsPreview          domain.TTSVoicePreviewUsecase
	catalog             usecase.RuntimeCatalogManager
	merchantPreparation usecase.MerchantPreparationManager
	outcomes            usecase.MerchantOutcomesReader
	orders              *usecase.OrderTrackingService
	byok                *usecase.AvatarConnectionService
	intake              *usecase.ProductIntakeService
}

// SetMerchantPreparation wires the bounded merchant authoring facade without
// changing the existing generic runtime-control constructor contract.
func (h *AIRuntimeHandler) SetMerchantPreparation(manager usecase.MerchantPreparationManager) {
	if h != nil {
		h.merchantPreparation = manager
	}
}

// SetAvatarCatalog wires the platform-owned picker read model without
// widening the established runtime-control constructor contract.
func (h *AIRuntimeHandler) SetAvatarCatalog(catalog domain.AvatarCatalogUsecase) {
	if h != nil {
		h.avatarCatalog = catalog
	}
}

// SetTTSVoices wires the cached Runtime voice list; without it the endpoint reports available=false.
func (h *AIRuntimeHandler) SetTTSVoices(voices domain.TTSVoiceUsecase) {
	if h != nil {
		h.ttsVoices = voices
	}
}

// SetTTSPreview wires the voice preview; without it the endpoint answers 503.
func (h *AIRuntimeHandler) SetTTSPreview(preview domain.TTSVoicePreviewUsecase) {
	if h != nil {
		h.ttsPreview = preview
	}
}

func NewAIRuntimeHandler(
	control domain.AIRuntimeControlUsecase,
	avatars domain.AIRuntimeAvatarUsecase,
	catalog ...usecase.RuntimeCatalogManager,
) *AIRuntimeHandler {
	handler := &AIRuntimeHandler{control: control, avatars: avatars}
	if len(catalog) > 0 {
		handler.catalog = catalog[0]
	}
	return handler
}

// RegisterRoutes mounts the tenant-safe Livento facade. Runtime credentials,
// runtime-only avatar IDs, and admin controls never cross this route boundary.
func (h *AIRuntimeHandler) RegisterRoutes(r chi.Router) {
	r.Get("/health", h.Health)
	r.Get("/ready", h.Readiness)
	r.Get("/avatar-catalog", h.ListAvatarCatalog)
	r.Get("/tts-voices", h.ListTTSVoices)
	r.Post("/tts-voices/preview", h.PreviewTTSVoice)
	h.registerAvatarConnectionRoutes(r)
	r.Route("/products/{productID}/intake", h.registerProductIntakeRoutes)

	r.Route("/sessions/{sessionID}", func(r chi.Router) {
		r.Get("/", h.GetSession)
		r.Get("/execution", h.GetExecution)
		r.Get("/live-follow", h.GetLiveFollow)
		r.With(requireAIRuntimeOperator).Get("/prepare-check", h.GetPrepareCheck)
		r.Get("/execution/commands/{commandID}", h.GetMerchantCommand)
		r.Get("/outcomes", h.GetMerchantOutcomes)
		r.Get("/order-tracking", h.GetOrderTracking)
		r.Get("/order-tracking/closers", h.GetOrderClosers)
		r.Delete("/order-tracking/closers", h.DeleteOrderClosers)
		r.Get("/order-tracking/settings", h.GetOrderTrackingSettings)
		r.Put("/order-tracking/settings", h.PutOrderTrackingSettings)
		r.With(requireAIRuntimeOperator).Post("/execution/commands", h.RequestExecutionCommand)
		r.With(requireAIRuntimeOperator).Post("/start", h.StartSession)
		r.With(requireAIRuntimeOperator).Post("/say", h.Say)
		r.With(requireAIRuntimeOperator).Post("/interrupt", h.Interrupt)
		r.With(requireAIRuntimeOperator).Post("/stop", h.Stop)
		r.With(requireAIRuntimeOperator).Post("/attach", h.Attach)
		r.With(requireAIRuntimeOperator).Post("/events", h.Events)
		r.With(requireAIRuntimeOperator).Patch("/config", h.ApplyConfig)
		r.With(requireAIRuntimeOperator).Put("/script-set", h.BindScriptSet)
		// Compatibility inputs are normalized to the canonical /events provider
		// contract inside the use case. New clients should call /events directly.
		r.With(requireAIRuntimeOperator).Post("/ingest", h.Ingest)
		r.With(requireAIRuntimeOperator).Post("/chat", h.Chat)
		r.With(requireAIRuntimeOperator).Post("/plan/create", h.CreatePlan)
		r.With(requireAIRuntimeOperator).Post("/catalog/prepare", h.PrepareCatalog)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation", h.CreateMerchantPreparation)
		r.With(requireAIRuntimeOperator).Get("/merchant-preparation", h.GetMerchantPreparation)
		r.With(requireAIRuntimeOperator).Put("/merchant-preparation/drafts", h.SaveMerchantDrafts)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/submit", h.SubmitMerchantPreparation)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/approve", h.ApproveMerchantPreparation)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/bind", h.BindMerchantPreparation)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/generate", h.GenerateMerchantPreparation)
		r.With(requireAIRuntimeOperator).Get("/merchant-preparation/policy", h.GetMerchantAuthoringPolicy)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/regenerate-part", h.RegenerateMerchantPart)
		r.With(requireAIRuntimeOperator).Get("/merchant-preparation/parts/{productID}/workflows/{workflowID}", h.GetMerchantPartWorkflow)
		r.With(requireAIRuntimeOperator).Get("/merchant-preparation/generation", h.GetMerchantGeneration)
		r.With(requireAIRuntimeOperator).Post("/merchant-preparation/generation/cancel", h.CancelMerchantGeneration)
		r.Post("/media/token", h.MintMediaToken)
		r.Post("/media/sources", h.MintMediaSources)
	})

	r.Route("/avatars", func(r chi.Router) {
		r.With(requireAIRuntimeOperator).Post("/", h.CreateAvatar)
		r.Get("/", h.ListAvatars)
		r.Route("/{avatarID}", func(r chi.Router) {
			r.Get("/", h.GetAvatar)
			r.With(requireAIRuntimeOperator).Put("/", h.UpdateAvatar)
			r.With(requireAIRuntimeOperator).Delete("/", h.DeleteAvatar)
			r.With(requireAIRuntimeOperator).Post("/idle/regenerate", h.RegenerateAvatarIdle)
		})
	})
}

func (h *AIRuntimeHandler) ListAvatarCatalog(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := runtimeTenantIdentity(w, r)
	if !ok {
		return
	}
	if h.avatarCatalog == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "AVATAR_CATALOG_DISABLED", "Avatar catalog is not configured")
		return
	}
	catalog, err := h.avatarCatalog.ListVisible(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"avatars": catalog})
}

// ListTTSVoices is a read-only picker feed for any workspace member (membership is enforced by the route middleware);
// a down or unconfigured TTS is still 200 with available=false.
func (h *AIRuntimeHandler) ListTTSVoices(w http.ResponseWriter, r *http.Request) {
	if _, ok := runtimeTenantIdentity(w, r); !ok {
		return
	}
	voices, available := []domain.TTSVoice{}, false
	if h.ttsVoices != nil {
		if v, ok := h.ttsVoices.List(r.Context()); ok {
			voices, available = v, true
		}
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"voices": voices, "available": available})
}

// PreviewTTSVoice plays one offered voice for any workspace member: the audio is the caller's own, so only the voice and
// a short text are accepted and the usecase rate-limits per workspace.
func (h *AIRuntimeHandler) PreviewTTSVoice(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := runtimeTenantIdentity(w, r)
	if !ok {
		return
	}
	if h.ttsPreview == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "TTS_PREVIEW_UNAVAILABLE", "Voice preview is not available")
		return
	}
	var body struct {
		VoiceID string `json:"voice_id"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_BODY", "voice_id and text are required")
		return
	}
	wav, err := h.ttsPreview.Preview(r.Context(), tenantID, body.VoiceID, body.Text)
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "private, max-age=600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wav)
	case errors.Is(err, domain.ErrTTSPreviewInvalid), errors.Is(err, domain.ErrTTSPreviewUnknown):
		response.Error(w, r, http.StatusBadRequest, "INVALID_PREVIEW", "Voice or text is not valid")
	case errors.Is(err, domain.ErrTTSPreviewRateLimited), errors.Is(err, domain.ErrTTSPreviewBusy):
		w.Header().Set("Retry-After", "10")
		response.Error(w, r, http.StatusTooManyRequests, "PREVIEW_BUSY", "Please try again in a few seconds")
	default:
		response.Error(w, r, http.StatusServiceUnavailable, "TTS_PREVIEW_UNAVAILABLE", "Voice preview is not available")
	}
}

func (h *AIRuntimeHandler) Health(w http.ResponseWriter, r *http.Request) {
	result, err := h.control.Health(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Readiness(w http.ResponseWriter, r *http.Request) {
	result, err := h.control.Readiness(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if !result.OK {
		status = http.StatusServiceUnavailable
	}
	response.JSON(w, r, status, result)
}

func (h *AIRuntimeHandler) StartSession(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.StartAIRuntimeSessionRequest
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
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, status, result)
}

func (h *AIRuntimeHandler) GetSession(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.GetSession(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Say(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeSayRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Say(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Interrupt(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if err := h.control.Interrupt(r.Context(), tenantID, sessionID); err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (h *AIRuntimeHandler) Stop(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if guard, ok := h.control.(interface {
		GuardLegacyStop(context.Context, string, string) error
	}); ok {
		if err := guard.GuardLegacyStop(r.Context(), tenantID, sessionID); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	result, err := h.control.Stop(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Attach(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeAttachRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Attach(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Events(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeEventsRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Events(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) ApplyConfig(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeRuntimeConfig
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.ApplyConfig(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) BindScriptSet(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeScriptSetBindingRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.BindScriptSet(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) Ingest(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeIngestRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.Ingest(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *AIRuntimeHandler) Chat(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimeChatRequest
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

func (h *AIRuntimeHandler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req domain.AIRuntimePlanRequest
	if err := decodeRuntimeJSON(r, &req, true); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.control.CreatePlan(r.Context(), tenantID, sessionID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) PrepareCatalog(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.catalog == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "AI_RUNTIME_CATALOG_DISABLED", "AI runtime catalog preparation is not configured")
		return
	}
	result, err := h.catalog.PrepareWithReport(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) MintMediaToken(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.MintMediaToken(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) MintMediaSources(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	result, err := h.control.MintMediaSources(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) CreateAvatar(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	actorID := middleware.GetUserID(r.Context())
	var req domain.CreateAIRuntimeAvatarRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.avatars.CreateAvatar(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, result)
}

func (h *AIRuntimeHandler) GetAvatar(w http.ResponseWriter, r *http.Request) {
	result, err := h.avatars.GetAvatar(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "avatarID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) ListAvatars(w http.ResponseWriter, r *http.Request) {
	result, err := h.avatars.ListAvatars(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		r.URL.Query().Get("ai_host_id"),
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"avatars": result})
}

func (h *AIRuntimeHandler) UpdateAvatar(w http.ResponseWriter, r *http.Request) {
	var req domain.UpdateAIRuntimeAvatarRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	result, err := h.avatars.UpdateAvatar(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		chi.URLParam(r, "avatarID"),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) DeleteAvatar(w http.ResponseWriter, r *http.Request) {
	err := h.avatars.DeleteAvatar(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "avatarID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"deleted": chi.URLParam(r, "avatarID")})
}

func (h *AIRuntimeHandler) RegenerateAvatarIdle(w http.ResponseWriter, r *http.Request) {
	result, err := h.avatars.RegenerateIdle(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "avatarID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *AIRuntimeHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var runtimeErr *usecase.AIRuntimeHTTPError
	switch {
	case errors.Is(err, domain.ErrExecutionCommandConflict):
		response.Error(w, r, http.StatusConflict, "DUPLICATE_COMMAND_CONFLICT", "command_id was already used with another intent")
	case errors.Is(err, domain.ErrUseExecutionCommand):
		response.Error(w, r, http.StatusConflict, "USE_EXECUTION_COMMAND", "P0 sessions accept only authorized execution commands")
	case errors.Is(err, domain.ErrDirectInputDisabled):
		response.Error(w, r, http.StatusConflict, "DIRECT_INPUT_DISABLED", "P0 sessions accept viewer input only through the moderated approved path")
	case errors.Is(err, domain.ErrNoSellableProducts):
		response.Error(w, r, http.StatusUnprocessableEntity, "NO_SELLABLE_PRODUCTS", "Phiên chưa có sản phẩm nào đang bán. Mở sản phẩm, đặt trạng thái Đang bán rồi lưu lại danh sách.")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
	case errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_SESSION_NOT_FOUND", "AI runtime session was not found")
	case errors.Is(err, domain.ErrAvatarPlanRequired):
		response.Error(w, r, http.StatusPaymentRequired, "AVATAR_PLAN_REQUIRED", "Avatar riêng chỉ dành cho workspace đang dùng gói trả phí.")
	case errors.Is(err, domain.ErrBYOKProviderUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "AVATAR_PROVIDER_UNAVAILABLE", "Chưa kiểm tra được gói của workspace. Hãy thử lại sau.")
	case errors.Is(err, domain.ErrAvatarConnectionUnavailable):
		response.Error(w, r, http.StatusConflict, "AVATAR_CONNECTION_UNAVAILABLE", "Kết nối avatar riêng không còn dùng được. Hãy thêm lại khóa hoặc chọn avatar khác.")
	case errors.Is(err, domain.ErrAIRuntimeAvatarNotFound):
		response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_AVATAR_NOT_FOUND", "AI runtime avatar was not found")
	case errors.Is(err, domain.ErrAIRuntimeIdempotency):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key or stream session was already used with another request")
	case errors.Is(err, domain.ErrAIRuntimeOperationPending):
		response.Error(w, r, http.StatusConflict, "AI_RUNTIME_OPERATION_PENDING", err.Error())
	case errors.Is(err, domain.ErrMerchantGenerationLimit):
		response.Error(w, r, http.StatusTooManyRequests, "SCRIPT_GENERATION_LIMIT", "Phiên này đã hết lượt AI soạn toàn bộ. Kịch bản hiện tại vẫn được giữ; bạn có thể soạn lại riêng phần cần sửa nếu còn lượt.")
	case errors.Is(err, domain.ErrMerchantFactsChanged):
		response.Error(w, r, http.StatusConflict, "MERCHANT_FACTS_CHANGED", "Danh sách sản phẩm, giá hoặc thông tin sản phẩm đã đổi sau khi soạn kịch bản. Hãy soạn lại kịch bản.")
	case errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
		response.Error(w, r, http.StatusConflict, "AI_RUNTIME_INVALID_STATE", err.Error())
	case errors.Is(err, domain.ErrEntitlementExhausted):
		response.Error(w, r, http.StatusConflict, "ENTITLEMENT_EXHAUSTED", "No live minutes available to start")
	case errors.Is(err, domain.ErrPrepareLimit):
		var limitErr *domain.PrepareLimitError
		limit := 3
		if errors.As(err, &limitErr) {
			limit = limitErr.Limit
		}
		response.Error(w, r, http.StatusTooManyRequests, "PREPARE_LIMIT_REACHED", fmt.Sprintf("Hôm nay bạn đã chuẩn bị %d phiên nhưng chưa phát. Hãy phát một phiên đã chuẩn bị hoặc thử lại vào ngày mai.", limit))
	case errors.Is(err, domain.ErrLiveCreditUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "LIVE_CREDIT_UNAVAILABLE", "Live minutes could not be reserved")
	case errors.As(err, &runtimeErr):
		status := runtimeErr.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		if code := usecase.AvatarErrorCode(runtimeErr.Detail); code != "" {
			// Stable BYOK avatar code from the Runtime (the Web shows a fixed Vietnamese message per code).
			response.Error(w, r, status, code, "Avatar provider rejected the request")
			return
		}
		response.Error(w, r, status, "AI_RUNTIME_UPSTREAM_ERROR", runtimeErr.Detail)
	case errors.Is(err, domain.ErrAIRuntimeUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "AI_RUNTIME_UNAVAILABLE", "AI runtime is unavailable")
	default:
		response.Error(w, r, http.StatusInternalServerError, "AI_RUNTIME_ERROR", "AI runtime operation failed")
	}
}

func runtimeTenantIdentity(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_PARAMS", "tenantID is required")
		return "", false
	}
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return "", false
	}
	return tenantID, true
}

func runtimeIdentity(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	sessionID := strings.TrimSpace(chi.URLParam(r, "sessionID"))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_PARAMS", "tenantID and sessionID are required")
		return "", "", "", false
	}
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return "", "", "", false
	}
	return tenantID, sessionID, actorID, true
}

func decodeRuntimeJSON(r *http.Request, dst any, optional bool) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return errors.New("request body must be valid JSON")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain exactly one JSON value")
	}
	return nil
}

func requireAIRuntimeOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch middleware.GetTenantRole(r.Context()) {
		case "owner", "admin":
			next.ServeHTTP(w, r)
		default:
			response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "owner or admin workspace role is required")
		}
	})
}
