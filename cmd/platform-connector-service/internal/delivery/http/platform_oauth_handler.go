package httpdelivery

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type PlatformOAuthHandler struct {
	service *usecase.PlatformOAuthService
	jwtCfg  config.JWTConfig
}

func NewPlatformOAuthHandler(service *usecase.PlatformOAuthService, jwtCfg config.JWTConfig) *PlatformOAuthHandler {
	return &PlatformOAuthHandler{service: service, jwtCfg: jwtCfg}
}

func (h *PlatformOAuthHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/platforms/{platform}", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.With(middleware.RequireRole("owner", "admin")).Post("/oauth/authorize", h.Authorize)
		r.With(middleware.RequireRole("owner", "admin")).Post("/oauth/token", h.Exchange)
		r.Get("/connections", h.ListConnections)
		r.With(middleware.RequireRole("owner", "admin")).Delete("/connections/{connectionID}", h.Disconnect)
		r.With(middleware.RequireRole("owner", "admin")).Post("/connections/{connectionID}/refresh", h.Refresh)
	})
}

func (h *PlatformOAuthHandler) Authorize(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req struct {
		RedirectURI string `json:"redirect_uri"`
	}
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.service.BuildAuthorizationURL(r.Context(), tenantID, actorID, chi.URLParam(r, "platform"), req.RedirectURI)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *PlatformOAuthHandler) Exchange(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req struct {
		Code        string `json:"code"`
		State       string `json:"state"`
		RedirectURI string `json:"redirect_uri"`
	}
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.service.ExchangeCode(r.Context(), tenantID, actorID, chi.URLParam(r, "platform"), req.Code, req.State, req.RedirectURI)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *PlatformOAuthHandler) ListConnections(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	items, err := h.service.ListConnections(r.Context(), tenantID, chi.URLParam(r, "platform"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"connections": items})
}

func (h *PlatformOAuthHandler) Disconnect(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	err := h.service.Disconnect(domain.WithActor(r.Context(), actorID), tenantID, chi.URLParam(r, "platform"), chi.URLParam(r, "connectionID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *PlatformOAuthHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	item, err := h.service.RefreshConnection(r.Context(), tenantID, chi.URLParam(r, "platform"), chi.URLParam(r, "connectionID"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, item)
}

func (h *PlatformOAuthHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if tenantID == "" || actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated workspace identity")
		return "", "", false
	}
	if !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập doanh nghiệp này")
		return "", "", false
	}
	return tenantID, actorID, true
}

func (h *PlatformOAuthHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrOAuthStateUnavailable):
		response.Error(w, r, http.StatusBadRequest, "OAUTH_STATE_UNAVAILABLE", "Yêu cầu kết nối đã hết hạn hoặc đã được sử dụng. Hãy bắt đầu lại từ Studio.")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrConnectionInUse):
		response.Error(w, r, http.StatusConflict, "PAGE_IN_USE", "Page này đang được dùng cho một phiên live. Hãy kết thúc hoặc huỷ phiên trước khi ngắt kết nối.")
	case errors.Is(err, domain.ErrConnectionNotFound):
		response.Error(w, r, http.StatusNotFound, "CONNECTION_NOT_FOUND", "Không tìm thấy kết nối nền tảng")
	case errors.Is(err, domain.ErrPlatformAuthorizationRequired):
		response.Error(w, r, http.StatusConflict, "PLATFORM_AUTHORIZATION_REQUIRED", "Quyền kết nối đã hết hiệu lực. Hãy kết nối lại tài khoản từ Studio.")
	case errors.Is(err, domain.ErrPlatformOAuthUnavailable):
		response.Error(w, r, http.StatusNotImplemented, "OAUTH_ADAPTER_UNAVAILABLE", "Nền tảng này chưa hỗ trợ kết nối tài khoản tự động")
	case errors.Is(err, domain.ErrPlatformOAuthNotConfigured):
		response.Error(w, r, http.StatusServiceUnavailable, "OAUTH_NOT_CONFIGURED", "Kết nối nền tảng chưa được cấu hình đầy đủ")
	case errors.Is(err, domain.ErrCredentialEncryption):
		response.Error(w, r, http.StatusServiceUnavailable, "CREDENTIAL_ENCRYPTION_UNAVAILABLE", "Kho bảo vệ thông tin kết nối chưa sẵn sàng")
	case errors.Is(err, provideroauth.ErrProvider):
		response.Error(w, r, http.StatusBadGateway, "PLATFORM_PROVIDER_ERROR", "Nền tảng chưa thể hoàn tất yêu cầu. Vui lòng thử lại")
	default:
		response.Error(w, r, http.StatusInternalServerError, "PLATFORM_OAUTH_FAILED", "Không thể hoàn tất kết nối nền tảng")
	}
}
