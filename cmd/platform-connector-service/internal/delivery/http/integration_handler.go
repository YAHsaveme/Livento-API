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

// RegisterRoutes adds plain routes, not a Route("/workspaces/{tenantID}/platforms") subtree. The OAuth
// subtree /workspaces/{tenantID}/platforms/{platform} is matched first for "catalog" and for
// "{platform}/integration-readiness" and answers 404, and the dedicated TikTok subtree does the same
// for tiktok. A static or deeper route beats both.
func (h *PlatformIntegrationHandler) RegisterRoutes(r chi.Router) {
	guarded := r.With(middleware.Auth(h.jwtCfg), middleware.WorkspaceContext)
	guarded.Get("/workspaces/{tenantID}/platforms/catalog", h.Catalog)
	guarded.Get("/workspaces/{tenantID}/platforms/{platform}/integration-readiness", h.Readiness)
	guarded.Get("/workspaces/{tenantID}/platforms/tiktok/integration-readiness", func(w http.ResponseWriter, req *http.Request) {
		chi.RouteContext(req.Context()).URLParams.Add("platform", "tiktok")
		h.Readiness(w, req)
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
