package httpdelivery

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type QueueHandler struct {
	usecase domain.QueueUsecase
	jwtCfg  config.JWTConfig
	logger  *slog.Logger
}

func NewQueueHandler(usecase domain.QueueUsecase, jwtCfg config.JWTConfig, logger *slog.Logger) *QueueHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &QueueHandler{
		usecase: usecase,
		jwtCfg:  jwtCfg,
		logger:  logger,
	}
}

func (h *QueueHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/moderation", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.Post("/evaluate", h.Evaluate)
	})

	r.Route("/workspaces/{tenantID}/moderation/queue", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)

		r.Get("/", h.List)
		r.Post("/", h.Create)

		r.Route("/{itemID}", func(r chi.Router) {
			r.Get("/", h.Get)
			r.Patch("/", h.Update)
			r.Delete("/", h.Delete)
			r.Post("/decision", h.Decide)
			r.Get("/events", h.ListEvents)
		})
	})
}

func (h *QueueHandler) Evaluate(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.EvaluateContentRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	result, err := h.usecase.Evaluate(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *QueueHandler) Create(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.CreateQueueItemRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}

	item, err := h.usecase.Create(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, item)
}

func (h *QueueHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	q := r.URL.Query()
	filter := domain.ListQueueItemsFilter{
		TenantID:       tenantID,
		SessionID:      strings.TrimSpace(q.Get("session_id")),
		Status:         domain.QueueStatus(strings.TrimSpace(q.Get("status"))),
		Severity:       domain.QueueSeverity(strings.TrimSpace(q.Get("severity"))),
		SourceType:     domain.QueueSourceType(strings.TrimSpace(q.Get("source_type"))),
		Platform:       strings.TrimSpace(q.Get("platform")),
		ReviewerID:     strings.TrimSpace(q.Get("reviewer_id")),
		Search:         strings.TrimSpace(q.Get("search")),
		IncludeDeleted: parseBoolQuery(r, "include_deleted", false),
		Limit:          parseIntQuery(r, "limit", 50),
		Offset:         parseIntQuery(r, "offset", 0),
	}

	result, err := h.usecase.List(r.Context(), actorID, filter)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *QueueHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	item, err := h.usecase.Get(r.Context(), tenantID, actorID, chi.URLParam(r, "itemID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, item)
}

func (h *QueueHandler) Update(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.UpdateQueueItemRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	item, err := h.usecase.Update(r.Context(), tenantID, actorID, chi.URLParam(r, "itemID"), req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, item)
}

func (h *QueueHandler) Decide(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.DecideQueueItemRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	item, err := h.usecase.Decide(r.Context(), tenantID, actorID, chi.URLParam(r, "itemID"), req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, item)
}

func (h *QueueHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	var req domain.DeleteQueueItemRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	if err := h.usecase.Delete(r.Context(), tenantID, actorID, chi.URLParam(r, "itemID"), req); err != nil {
		h.handleError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *QueueHandler) ListEvents(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}

	events, err := h.usecase.ListEvents(
		r.Context(),
		tenantID,
		actorID,
		chi.URLParam(r, "itemID"),
		parseIntQuery(r, "limit", 50),
		parseIntQuery(r, "offset", 0),
	)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"events": events})
}

func (h *QueueHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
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

func (h *QueueHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrQueueItemNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrPermissionDenied):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, domain.ErrChatApprovalRequiresDecision):
		response.Error(w, r, http.StatusBadRequest, "CHAT_APPROVAL_REQUIRES_DECISION", err.Error())
	case errors.Is(err, domain.ErrChatApprovalUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "CHAT_APPROVAL_UNAVAILABLE", err.Error())
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrDuplicateItem):
		response.Error(w, r, http.StatusConflict, "DUPLICATE_ITEM", err.Error())
	case errors.Is(err, domain.ErrTerminalStatus):
		response.Error(w, r, http.StatusConflict, "TERMINAL_STATUS", err.Error())
	default:
		h.logger.Error("moderation queue request failed", "error", err)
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
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

func parseBoolQuery(r *http.Request, key string, fallback bool) bool {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return value
}
