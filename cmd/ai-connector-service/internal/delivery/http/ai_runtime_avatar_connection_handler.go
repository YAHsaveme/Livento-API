package http

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// SetAvatarConnections wires the BYOK avatar routes (LIVENTO_BYOK_AVATAR_ENABLED). Unset (the default) every route answers
// 404 BYOK_AVATAR_DISABLED and does no work.
func (h *AIRuntimeHandler) SetAvatarConnections(svc *usecase.AvatarConnectionService) {
	if h != nil {
		h.byok = svc
	}
}

var (
	byokReadRoles  = map[string]bool{"owner": true, "admin": true, "operator": true}
	byokWriteRoles = map[string]bool{"owner": true, "admin": true}
)

const (
	byokConnectionBodyLimit = 4 << 10
	byokAvatarBodyLimit     = 16 << 10
)

func (h *AIRuntimeHandler) registerAvatarConnectionRoutes(r chi.Router) {
	r.Get("/avatar-connections", h.ListAvatarConnections)
	r.Post("/avatar-connections", h.CreateAvatarConnection)
	r.Post("/avatar-connections/{connectionID}/check", h.CheckAvatarConnection)
	r.Delete("/avatar-connections/{connectionID}", h.DeleteAvatarConnection)
	r.Get("/byok-avatars", h.ListByokAvatars)
	r.Post("/byok-avatars", h.CreateByokAvatar)
	r.Patch("/byok-avatars/{avatarID}", h.UpdateByokAvatar)
	r.Delete("/byok-avatars/{avatarID}", h.RetireByokAvatar)
}

// byokGate: flag off => 404 before anything else, then identity, then role.
func (h *AIRuntimeHandler) byokGate(w http.ResponseWriter, r *http.Request, roles map[string]bool) (string, string, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.byok == nil {
		response.Error(w, r, http.StatusNotFound, "BYOK_AVATAR_DISABLED", "Tính năng avatar riêng chưa được bật.")
		return "", "", false
	}
	tenantID, ok := runtimeTenantIdentity(w, r)
	if !ok {
		return "", "", false
	}
	if !roles[middleware.GetTenantRole(r.Context())] {
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "Vai trò hiện tại không được dùng avatar riêng.")
		return "", "", false
	}
	return tenantID, strings.TrimSpace(middleware.GetUserID(r.Context())), true
}

func decodeBYOK(w http.ResponseWriter, r *http.Request, dst any, optional bool, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := decodeRuntimeJSON(r, dst, optional); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Dữ liệu gửi lên không hợp lệ.")
		return false
	}
	return true
}

func (h *AIRuntimeHandler) ListAvatarConnections(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.byokGate(w, r, byokReadRoles)
	if !ok {
		return
	}
	out, err := h.byok.Overview(r.Context(), tenantID)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) CreateAvatarConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	var in usecase.CreateAvatarConnectionInput
	if !decodeBYOK(w, r, &in, false, byokConnectionBodyLimit) {
		return
	}
	out, err := h.byok.Create(r.Context(), tenantID, actorID, in)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, out)
}

func (h *AIRuntimeHandler) CheckAvatarConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	var in struct {
		AvatarID string `json:"avatar_id"`
	}
	if !decodeBYOK(w, r, &in, true, byokConnectionBodyLimit) {
		return
	}
	out, err := h.byok.Check(r.Context(), tenantID, actorID, chi.URLParam(r, "connectionID"), in.AvatarID)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) DeleteAvatarConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	out, err := h.byok.Delete(r.Context(), tenantID, actorID, chi.URLParam(r, "connectionID"))
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) ListByokAvatars(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.byokGate(w, r, byokReadRoles)
	if !ok {
		return
	}
	list, err := h.byok.ListAvatars(r.Context(), tenantID)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"avatars": list})
}

func (h *AIRuntimeHandler) CreateByokAvatar(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	var in usecase.ByokAvatarInput
	if !decodeBYOK(w, r, &in, false, byokAvatarBodyLimit) {
		return
	}
	out, err := h.byok.CreateAvatar(r.Context(), tenantID, actorID, in)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, out)
}

func (h *AIRuntimeHandler) UpdateByokAvatar(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	var in usecase.ByokAvatarPatchInput
	if !decodeBYOK(w, r, &in, false, byokAvatarBodyLimit) {
		return
	}
	out, err := h.byok.UpdateAvatar(r.Context(), tenantID, actorID, chi.URLParam(r, "avatarID"), in)
	if err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) RetireByokAvatar(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.byokGate(w, r, byokWriteRoles)
	if !ok {
		return
	}
	id := chi.URLParam(r, "avatarID")
	if err := h.byok.RetireAvatar(r.Context(), tenantID, actorID, id); err != nil {
		writeBYOKError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"id": id, "retired": true})
}

// writeBYOKError maps service errors to the documented codes. No branch echoes an error text that could hold a secret:
// only fixed messages, and validation messages built from field names.
func writeBYOKError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *usecase.RateLimitedError
	switch {
	case errors.As(err, &limited):
		wait := int(limited.RetryAfter.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		response.Error(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "Bạn thao tác quá nhiều lần. Vui lòng thử lại sau.")
	case errors.Is(err, domain.ErrAvatarPlanRequired):
		response.Error(w, r, http.StatusPaymentRequired, "AVATAR_PLAN_REQUIRED", "Avatar riêng chỉ dành cho workspace đang dùng gói trả phí.")
	case errors.Is(err, usecase.ErrAcceptTerms):
		response.Error(w, r, http.StatusBadRequest, "ACCEPT_TERMS_REQUIRED", "Bạn cần xác nhận tài khoản và avatar thuộc quyền sử dụng của mình.")
	case errors.Is(err, usecase.ErrProviderNotAvailable):
		response.Error(w, r, http.StatusBadRequest, "AVATAR_PROVIDER_NOT_AVAILABLE", "Nhà cung cấp này chưa được hỗ trợ.")
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
	case errors.Is(err, domain.ErrAvatarConnectionLimit):
		response.Error(w, r, http.StatusConflict, "AVATAR_CONNECTION_LIMIT", "Mỗi workspace chỉ có tối đa 5 kết nối avatar riêng.")
	case errors.Is(err, domain.ErrAvatarConnectionNotFound):
		response.Error(w, r, http.StatusNotFound, "AVATAR_CONNECTION_NOT_FOUND", "Không tìm thấy kết nối avatar.")
	case errors.Is(err, domain.ErrAvatarConnectionUnavailable):
		response.Error(w, r, http.StatusConflict, "AVATAR_CONNECTION_UNAVAILABLE", "Kết nối avatar riêng không còn dùng được. Hãy thêm lại khóa hoặc chọn avatar khác.")
	case errors.Is(err, domain.ErrBYOKAvatarNotFound):
		response.Error(w, r, http.StatusNotFound, "AVATAR_NOT_FOUND", "Không tìm thấy avatar.")
	case errors.Is(err, domain.ErrBYOKAvatarDuplicate):
		response.Error(w, r, http.StatusConflict, "AVATAR_DUPLICATE", "Avatar này đã được thêm trong workspace.")
	case errors.Is(err, domain.ErrBYOKAvatarInUse):
		response.Error(w, r, http.StatusConflict, "AVATAR_IN_USE", "Avatar đã được dùng trong phiên live: hãy tạo avatar mới thay vì đổi mã.")
	case errors.Is(err, domain.ErrBYOKProviderUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "AVATAR_PROVIDER_UNAVAILABLE", "Chưa kiểm tra được lúc này. Vui lòng thử lại sau.")
	default:
		response.Error(w, r, http.StatusInternalServerError, "AVATAR_CONNECTION_ERROR", "Không xử lý được yêu cầu avatar riêng.")
	}
}
