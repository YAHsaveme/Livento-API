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

type PlatformIntegrationHandler struct {
	service *usecase.PlatformIntegrationService
	jwtCfg  config.JWTConfig
}

func NewPlatformIntegrationHandler(service *usecase.PlatformIntegrationService, jwtCfg config.JWTConfig) *PlatformIntegrationHandler {
	return &PlatformIntegrationHandler{service: service, jwtCfg: jwtCfg}
}

func (h *PlatformIntegrationHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/platforms", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.Get("/catalog", h.Catalog)
		r.Get("/{platform}/integration-readiness", h.Readiness)
	})
}

func (h *PlatformIntegrationHandler) Catalog(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.authorizedTenant(w, r)
	if !ok {
		return
	}
	result, err := h.service.Catalog(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *PlatformIntegrationHandler) Readiness(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.authorizedTenant(w, r)
	if !ok {
		return
	}
	result, err := h.service.Readiness(r.Context(), tenantID, chi.URLParam(r, "platform"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *PlatformIntegrationHandler) authorizedTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "TENANT_REQUIRED", "Thiếu mã không gian làm việc")
		return "", false
	}
	if !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập không gian làm việc này")
		return "", false
	}
	return tenantID, true
}

func (h *PlatformIntegrationHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrUnsupportedPlatform):
		response.Error(w, r, http.StatusNotFound, "PLATFORM_NOT_SUPPORTED", "Nền tảng chưa có trong catalog LIVENTO")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "PLATFORM_CATALOG_FAILED", "Không thể tải trạng thái tích hợp nền tảng")
	}
}
