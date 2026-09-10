package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type PlatformAdapterRouterUsecase interface {
	RouteLivestreamEvent(ctx context.Context, req domain.PlatformLivestreamRouteRequest) (*domain.PlatformLivestreamRouteResult, error)
}

type PlatformAdapterHandler struct {
	router  PlatformAdapterRouterUsecase
	enabled bool
}

func NewPlatformAdapterHandler(r chi.Router, router PlatformAdapterRouterUsecase, jwtCfg config.JWTConfig) {
	NewPlatformAdapterHandlerWithOptions(r, router, jwtCfg, true)
}

// NewPlatformAdapterHandlerWithOptions registers the authenticated event simulator.
// Production callers should keep enabled=false and use signed provider webhooks instead.
func NewPlatformAdapterHandlerWithOptions(r chi.Router, router PlatformAdapterRouterUsecase, jwtCfg config.JWTConfig, enabled bool) {
	h := &PlatformAdapterHandler{router: router, enabled: enabled}

	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(jwtCfg))
		r.Post("/livestream/{platform}/events", h.RouteLivestreamEvent)
		r.Post("/platforms/{platform}/livestream/events", h.RouteLivestreamEvent)
	})
}

func (h *PlatformAdapterHandler) RouteLivestreamEvent(w http.ResponseWriter, r *http.Request) {
	if !h.enabled {
		response.Error(w, r, http.StatusForbidden, "PLATFORM_EVENT_SIMULATOR_DISABLED", "Platform event simulator is disabled")
		return
	}
	req, err := decodePlatformAdapterRequest(w, r)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	req.Platform = strings.TrimSpace(chi.URLParam(r, "platform"))
	if !middleware.HasTenant(r.Context(), req.TenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền gửi sự kiện cho không gian làm việc này")
		return
	}

	if !tenantOperator(r, req.TenantID) {
		response.Error(w, r, http.StatusForbidden, "ROLE_FORBIDDEN", "Only workspace owners and admins can simulate platform events")
		return
	}

	result, err := h.router.RouteLivestreamEvent(r.Context(), req)
	if err != nil {
		writePlatformAdapterError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Status == "duplicate" {
		status = http.StatusOK
	}
	response.JSON(w, r, status, result)
}

func decodePlatformAdapterRequest(w http.ResponseWriter, r *http.Request) (domain.PlatformLivestreamRouteRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()

	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		return domain.PlatformLivestreamRouteRequest{}, err
	}

	req := domain.PlatformLivestreamRouteRequest{
		TenantID:             firstBodyString(body, "tenant_id", "tenantId"),
		SessionID:            firstBodyString(body, "session_id", "sessionId"),
		StreamID:             firstBodyString(body, "stream_id", "streamId"),
		Platform:             firstBodyString(body, "platform"),
		PlatformConnectionID: firstBodyString(body, "platform_connection_id", "platformConnectionId", "connection_id"),
		PlatformAccountID:    firstBodyString(body, "platform_account_id", "platformAccountId", "external_account_id"),
		Source:               firstBodyString(body, "source"),
		EventID:              firstBodyString(body, "event_id", "eventId"),
		RequestID:            firstBodyString(body, "request_id", "requestId"),
		CorrelationID:        firstBodyString(body, "correlation_id", "correlationId"),
		IdempotencyKey:       firstBodyString(body, "idempotency_key", "idempotencyKey"),
		ReceivedAt:           firstBodyString(body, "received_at", "receivedAt", "timestamp"),
		Metadata:             firstBodyMap(body, "metadata"),
	}

	if req.TenantID == "" {
		req.TenantID = strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	}
	if req.SessionID == "" {
		req.SessionID = firstNonEmptyHTTP(r.URL.Query().Get("session_id"), r.URL.Query().Get("stream_id"))
	}
	if req.StreamID == "" {
		req.StreamID = strings.TrimSpace(r.URL.Query().Get("stream_id"))
	}
	if req.CorrelationID == "" {
		req.CorrelationID = strings.TrimSpace(r.URL.Query().Get("correlation_id"))
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.URL.Query().Get("idempotency_key"))
	}
	if req.RequestID == "" {
		req.RequestID = strings.TrimSpace(r.URL.Query().Get("request_id"))
	}

	if payload, ok := body["payload"].(map[string]any); ok {
		req.Payload = payload
	} else {
		req.Payload = body
	}
	return req, nil
}

func writePlatformAdapterError(w http.ResponseWriter, r *http.Request, err error) {
	if usecase.IsValidationError(err) {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	if errors.Is(err, domain.ErrUnsupportedPlatform) {
		response.Error(w, r, http.StatusNotFound, "UNSUPPORTED_PLATFORM", err.Error())
		return
	}
	if errors.Is(err, context.Canceled) {
		response.Error(w, r, http.StatusRequestTimeout, "REQUEST_CANCELED", "request canceled")
		return
	}
	response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "platform event route failed")
}

func firstBodyString(body map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := body[key]
		if !ok || value == nil {
			continue
		}
		switch typed := value.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				return trimmed
			}
		case json.Number:
			return typed.String()
		case float64:
			if typed == float64(int64(typed)) {
				return strconv.FormatInt(int64(typed), 10)
			}
			return strconv.FormatFloat(typed, 'f', -1, 64)
		}
	}
	return ""
}

func firstBodyMap(body map[string]any, key string) map[string]any {
	value, ok := body[key]
	if !ok {
		return nil
	}
	mapped, _ := value.(map[string]any)
	return mapped
}

func firstNonEmptyHTTP(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
