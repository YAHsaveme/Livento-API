package httpdelivery

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

const commentRelayBodyLimit = 32 << 10

type CommentRelayHandler struct {
	service *usecase.CommentRelayService
	jwtCfg  config.JWTConfig
}

func NewCommentRelayHandler(service *usecase.CommentRelayService, jwtCfg config.JWTConfig) *CommentRelayHandler {
	return &CommentRelayHandler{service: service, jwtCfg: jwtCfg}
}

func (h *CommentRelayHandler) RegisterRoutes(r chi.Router) {
	r.Post("/comment-relay/messages", h.Ingest)
	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.With(middleware.RequireRole("owner", "admin")).Post("/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants", h.Create)
		r.With(middleware.RequireRole("owner", "admin")).Get("/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants", h.List)
		r.With(middleware.RequireRole("owner", "admin")).Delete("/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants/{grantID}", h.Revoke)
	})
}

func (h *CommentRelayHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req domain.CreateCommentRelayGrantRequest
	if err := decodeCommentRelayJSON(w, r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	created, err := h.service.Create(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		chi.URLParam(r, "sessionID"),
		middleware.GetUserID(r.Context()),
		req,
	)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	response.JSON(w, r, http.StatusCreated, created)
}

func (h *CommentRelayHandler) List(w http.ResponseWriter, r *http.Request) {
	items, err := h.service.List(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "sessionID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"grants": items})
}

func (h *CommentRelayHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	err := h.service.Revoke(
		r.Context(),
		chi.URLParam(r, "tenantID"),
		chi.URLParam(r, "sessionID"),
		chi.URLParam(r, "grantID"),
		middleware.GetUserID(r.Context()),
	)
	if err != nil {
		if errors.Is(err, domain.ErrCommentRelayGrantNotFound) {
			response.Error(w, r, http.StatusNotFound, "COMMENT_RELAY_GRANT_NOT_FOUND", "Comment relay grant not found")
			return
		}
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CommentRelayHandler) Ingest(w http.ResponseWriter, r *http.Request) {
	token := bearerCredential(r.Header.Get("Authorization"))
	if token == "" {
		response.Error(w, r, http.StatusUnauthorized, "COMMENT_RELAY_UNAUTHORIZED", "Invalid or missing comment relay credential")
		return
	}
	var req domain.CommentRelayMessageRequest
	if err := decodeCommentRelayJSON(w, r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.service.Ingest(r.Context(), token, req)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusAccepted
	if result.Duplicate {
		status = http.StatusOK
	}
	response.JSON(w, r, status, result)
}

func (h *CommentRelayHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrValidation), usecase.IsValidationError(err):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrCommentRelayRateLimited):
		w.Header().Set("Retry-After", "1")
		response.Error(w, r, http.StatusTooManyRequests, "COMMENT_RELAY_RATE_LIMITED", "Comment relay rate limit exceeded")
	case errors.Is(err, domain.ErrCommentRelayGrantNotFound),
		errors.Is(err, domain.ErrCommentRelayGrantExpired),
		errors.Is(err, domain.ErrCommentRelayGrantRevoked):
		response.Error(w, r, http.StatusUnauthorized, "COMMENT_RELAY_UNAUTHORIZED", "Invalid or expired comment relay credential")
	case errors.Is(err, domain.ErrCommentRelaySessionInactive):
		response.Error(w, r, http.StatusConflict, "COMMENT_RELAY_SESSION_INACTIVE", "The livestream session is not available for comment relay")
	case errors.Is(err, domain.ErrCommentRelayGrantLimit):
		response.Error(w, r, http.StatusConflict, "COMMENT_RELAY_GRANT_LIMIT", "Revoke an active comment relay connection before creating another")
	case errors.Is(err, domain.ErrCommentIdempotencyConflict):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "COMMENT_RELAY_ERROR", "Comment relay operation failed")
	}
}

func decodeCommentRelayJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, commentRelayBodyLimit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain exactly one JSON object")
	}
	return nil
}

func bearerCredential(header string) string {
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	value := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if value == "" || len(value) > 128 || strings.ContainsAny(value, " \t\r\n") {
		return ""
	}
	return value
}
