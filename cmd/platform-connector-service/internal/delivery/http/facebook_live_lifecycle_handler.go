package httpdelivery

import (
	"encoding/json"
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

type FacebookLiveLifecycleHandler struct {
	service *usecase.FacebookLiveLifecycle
	jwtCfg  config.JWTConfig
}

func NewFacebookLiveLifecycleHandler(service *usecase.FacebookLiveLifecycle, jwtCfg config.JWTConfig) *FacebookLiveLifecycleHandler {
	return &FacebookLiveLifecycleHandler{service: service, jwtCfg: jwtCfg}
}

func (h *FacebookLiveLifecycleHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces/{tenantID}/platforms/facebook/sessions/{sessionID}/live", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg), middleware.WorkspaceContext)
		r.With(middleware.RequireRole("owner", "admin")).Post("/binding", h.CreateOrVerify)
		r.Get("/binding", h.Status)
		r.With(middleware.RequireRole("owner", "admin")).Post("/binding/publish", h.Publish)
		r.With(middleware.RequireRole("owner", "admin")).Post("/binding/end", h.End)
	})
}

func (h *FacebookLiveLifecycleHandler) CreateOrVerify(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := h.identity(w, r, true)
	if !ok {
		return
	}
	var body struct {
		PlatformConnectionID string `json:"platform_connection_id"`
		PageID               string `json:"page_id"`
		ExistingLiveID       string `json:"existing_live_id"`
		Title                string `json:"title"`
		Description          string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.serviceOrUnavailable(func(service *usecase.FacebookLiveLifecycle) (*domain.FacebookLiveBinding, error) {
		return service.CreateOrVerifyBinding(r.Context(), domain.FacebookLiveBindingRequest{TenantID: tenantID, SessionID: sessionID, PlatformConnectionID: body.PlatformConnectionID, PageID: body.PageID, ExistingLiveID: body.ExistingLiveID, ActorID: actorID}, body.Title, body.Description)
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeBinding(w, r, http.StatusCreated, result)
}

func (h *FacebookLiveLifecycleHandler) Status(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := h.identity(w, r, false)
	if !ok {
		return
	}
	result, err := h.serviceOrUnavailable(func(service *usecase.FacebookLiveLifecycle) (*domain.FacebookLiveBinding, error) {
		return service.Status(r.Context(), tenantID, sessionID)
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeBinding(w, r, http.StatusOK, result)
}

func (h *FacebookLiveLifecycleHandler) Publish(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := h.identity(w, r, true)
	if !ok {
		return
	}
	result, err := h.serviceOrUnavailable(func(service *usecase.FacebookLiveLifecycle) (*domain.FacebookLiveBinding, error) {
		return service.Publish(r.Context(), tenantID, sessionID)
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeBinding(w, r, http.StatusOK, result)
}

func (h *FacebookLiveLifecycleHandler) End(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := h.identity(w, r, true)
	if !ok {
		return
	}
	result, err := h.serviceOrUnavailable(func(service *usecase.FacebookLiveLifecycle) (*domain.FacebookLiveBinding, error) {
		return service.End(r.Context(), tenantID, sessionID)
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.writeBinding(w, r, http.StatusOK, result)
}

func (h *FacebookLiveLifecycleHandler) identity(w http.ResponseWriter, r *http.Request, requireActor bool) (string, string, string, bool) {
	tenantID, sessionID := strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID"))
	actorID := strings.TrimSpace(middleware.GetUserID(r.Context()))
	if tenantID == "" || sessionID == "" || (requireActor && actorID == "") {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated workspace identity")
		return "", "", "", false
	}
	if !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập không gian làm việc này")
		return "", "", "", false
	}
	return tenantID, sessionID, actorID, true
}

func (h *FacebookLiveLifecycleHandler) serviceOrUnavailable(call func(*usecase.FacebookLiveLifecycle) (*domain.FacebookLiveBinding, error)) (*domain.FacebookLiveBinding, error) {
	if h.service == nil {
		return nil, domain.ErrFacebookLiveAccessDenied
	}
	return call(h.service)
}

func (h *FacebookLiveLifecycleHandler) writeBinding(w http.ResponseWriter, r *http.Request, status int, binding *domain.FacebookLiveBinding) {
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, status, binding)
}

func (h *FacebookLiveLifecycleHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrFacebookLiveBindingNotFound):
		response.Error(w, r, http.StatusNotFound, "FACEBOOK_LIVE_BINDING_NOT_FOUND", "Không tìm thấy liên kết Facebook Live")
	case errors.Is(err, domain.ErrFacebookLiveBindingOwnership):
		response.Error(w, r, http.StatusForbidden, "FACEBOOK_LIVE_BINDING_OWNERSHIP", "Liên kết Facebook Live không thuộc Page, kết nối hoặc phiên này")
	case errors.Is(err, domain.ErrFacebookLiveBindingInProgress):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_BINDING_IN_PROGRESS", "Facebook Live đang được tạo; không tạo lại")
	case errors.Is(err, domain.ErrFacebookLiveReconciliationRequired):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_RECONCILIATION_REQUIRED", "Kết quả tạo Facebook Live chưa xác định; cần đối soát trước khi thử lại")
	case errors.Is(err, domain.ErrFacebookLiveDestinationMissing):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_DESTINATION_MISSING", "Facebook Live không có đích phát an toàn")
	case errors.Is(err, domain.ErrFacebookLiveAccessDenied):
		response.Error(w, r, http.StatusForbidden, "FACEBOOK_LIVE_ACCESS_DENIED", "Facebook Live chưa được phép cho kết nối này")
	case errors.Is(err, domain.ErrFacebookLiveProviderStateIncompatible):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_STATE_INCOMPATIBLE", "Trạng thái Facebook Live không tương thích")
	default:
		response.Error(w, r, http.StatusBadGateway, "FACEBOOK_LIVE_PROVIDER_ERROR", "Facebook chưa thể hoàn tất yêu cầu Live")
	}
}
