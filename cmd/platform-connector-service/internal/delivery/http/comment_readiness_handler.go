package httpdelivery

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type SessionCommentReadinessHandler struct {
	service *usecase.SessionCommentReadinessService
	jwtCfg  config.JWTConfig
}

func NewSessionCommentReadinessHandler(service *usecase.SessionCommentReadinessService, jwtCfg config.JWTConfig) *SessionCommentReadinessHandler {
	return &SessionCommentReadinessHandler{service: service, jwtCfg: jwtCfg}
}

func (h *SessionCommentReadinessHandler) RegisterRoutes(r chi.Router) {
	r.With(middleware.Auth(h.jwtCfg), middleware.WorkspaceContext).
		Get("/workspaces/{tenantID}/platforms/sessions/{sessionID}/comment-readiness", h.Get)
}

func (h *SessionCommentReadinessHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	sessionID := strings.TrimSpace(chi.URLParam(r, "sessionID"))
	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Thiếu mã không gian làm việc hoặc phiên livestream")
		return
	}
	if !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập không gian làm việc này")
		return
	}

	result, err := h.service.Get(r.Context(), tenantID, sessionID)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrSessionCommentReadinessNotFound):
			response.Error(w, r, http.StatusNotFound, "STREAM_NOT_FOUND", "Không tìm thấy phiên livestream")
		case errors.Is(err, domain.ErrValidation):
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		default:
			response.Error(w, r, http.StatusInternalServerError, "COMMENT_READINESS_FAILED", "Không thể kiểm tra luồng bình luận")
		}
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, result)
}
