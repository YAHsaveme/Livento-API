package httpdelivery

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type ChatSimulatorHandler struct {
	usecase domain.ChatSimulatorUsecase
	jwtCfg  config.JWTConfig
	logger  *slog.Logger
}

func NewChatSimulatorHandler(usecase domain.ChatSimulatorUsecase, jwtCfg config.JWTConfig, logger *slog.Logger) *ChatSimulatorHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &ChatSimulatorHandler{
		usecase: usecase,
		jwtCfg:  jwtCfg,
		logger:  logger,
	}
}

func (h *ChatSimulatorHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/streams/{sessionID}/simulator/chat", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		r.Post("/messages", h.SimulateMessage)
		r.Post("/batches", h.SimulateBatch)
		r.Post("/scenarios", h.SimulateScenario)
		r.Get("/messages", h.ListMessages)
	})
}

func (h *ChatSimulatorHandler) SimulateMessage(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.SimulateChatMessageRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	event, err := h.usecase.SimulateMessage(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, event)
}

func (h *ChatSimulatorHandler) SimulateBatch(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.SimulateChatBatchRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	result, err := h.usecase.SimulateBatch(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, result)
}

func (h *ChatSimulatorHandler) SimulateScenario(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.SimulateChatScenarioRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	result, err := h.usecase.SimulateScenario(r.Context(), tenantID, sessionID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, result)
}

func (h *ChatSimulatorHandler) ListMessages(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	messages, err := h.usecase.ListMessages(
		r.Context(),
		tenantID,
		sessionID,
		parseIntQuery(r, "limit", 50),
		parseIntQuery(r, "offset", 0),
	)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"messages": messages})
}

func (h *ChatSimulatorHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
	tenantID := chi.URLParam(r, "tenantID")
	sessionID := chi.URLParam(r, "sessionID")
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return "", "", "", false
	}
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Missing tenant id")
		return "", "", "", false
	}
	if sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Missing session id")
		return "", "", "", false
	}
	return tenantID, sessionID, actorID, true
}

func (h *ChatSimulatorHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrChatSimulatorDisabled):
		response.Error(w, r, http.StatusForbidden, "CHAT_SIMULATOR_DISABLED", err.Error())
	case errors.Is(err, domain.ErrSessionNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrInvalidStatus):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrTerminalSession):
		response.Error(w, r, http.StatusConflict, "TERMINAL_SESSION", err.Error())
	default:
		h.logger.Error("chat simulator request failed", "error", err)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "An unexpected error occurred")
	}
}

type SSEChatEventPublisher struct {
	broker *SSEBroker
}

func NewSSEChatEventPublisher(broker *SSEBroker) *SSEChatEventPublisher {
	return &SSEChatEventPublisher{broker: broker}
}

func (p *SSEChatEventPublisher) PublishChatEvent(_ context.Context, event *domain.SimulatedChatMessage) error {
	if p == nil || p.broker == nil || event == nil {
		return nil
	}
	p.broker.Publish(event.TenantID, event.SessionID, domain.EventChatMessageReceived, event)
	return nil
}
