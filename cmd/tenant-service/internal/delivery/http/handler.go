package httpdelivery

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-playground/validator/v10"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/cmd/tenant-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// TenantHandler exposes HTTP endpoints for workspace/tenant management.
type TenantHandler struct {
	usecase   domain.TenantUsecase
	jwtCfg    config.JWTConfig
	validator *validator.Validate
}

// NewTenantHandler creates a new tenant HTTP handler.
func NewTenantHandler(uc domain.TenantUsecase, jwtCfg config.JWTConfig) *TenantHandler {
	return &TenantHandler{
		usecase:   uc,
		jwtCfg:    jwtCfg,
		validator: validator.New(),
	}
}

// RegisterRoutes registers all tenant routes on the router.
func (h *TenantHandler) RegisterRoutes(r chi.Router) {
	r.Route("/workspaces", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))

		r.Post("/", h.CreateWorkspace)
		r.Get("/", h.ListWorkspaces)
		r.Post("/invitations/accept", h.AcceptInvitation)

		r.Route("/{tenantID}", func(r chi.Router) {
			r.Get("/", h.GetWorkspace)
			r.Put("/", h.UpdateWorkspace)
			r.Delete("/", h.DeleteWorkspace)
			r.Post("/ownership/transfer", h.TransferOwnership)
			r.Get("/profile", h.GetProfile)
			r.Put("/profile", h.UpdateProfile)
			r.Get("/audit-events", h.ListAuditEvents)

			// Member management
			r.Route("/members", func(r chi.Router) {
				r.Get("/", h.ListMembers)
				r.Post("/", h.InviteMember)
				r.Put("/{userID}", h.UpdateMemberRole)
				r.Delete("/{userID}", h.RemoveMember)
			})
			r.Route("/invitations", func(r chi.Router) {
				r.Get("/", h.ListInvitations)
				r.Post("/", h.CreateInvitation)
				r.Delete("/{invitationID}", h.RevokeInvitation)
			})
		})
	})
}

// --- Workspace CRUD ---

func (h *TenantHandler) CreateWorkspace(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return
	}

	var req domain.CreateWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if err := h.validator.Struct(req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}

	tenant, err := h.usecase.CreateWorkspace(r.Context(), userID, &req)
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", err.Error())
		return
	}

	response.JSON(w, r, http.StatusCreated, tenant)
}

func (h *TenantHandler) ListWorkspaces(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return
	}

	tenants, err := h.usecase.GetUserWorkspaces(r.Context(), userID)
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", err.Error())
		return
	}

	response.JSON(w, r, http.StatusOK, tenants)
}

func (h *TenantHandler) GetWorkspace(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")

	tenant, err := h.usecase.GetWorkspace(r.Context(), userID, tenantID)
	if err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, tenant)
}

func (h *TenantHandler) UpdateWorkspace(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")

	var req domain.UpdateWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	tenant, err := h.usecase.UpdateWorkspace(r.Context(), userID, tenantID, &req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, tenant)
}

func (h *TenantHandler) DeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")

	if err := h.usecase.DeleteWorkspace(r.Context(), userID, tenantID); err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Workspace deleted"})
}

// --- Member management ---

func (h *TenantHandler) InviteMember(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")

	var req domain.InviteMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if err := h.validator.Struct(req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}

	member, err := h.usecase.InviteMember(r.Context(), userID, tenantID, &req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusCreated, member)
}

func (h *TenantHandler) ListMembers(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")

	members, err := h.usecase.ListMembers(r.Context(), userID, tenantID)
	if err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, members)
}

func (h *TenantHandler) UpdateMemberRole(w http.ResponseWriter, r *http.Request) {
	actorID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")
	targetUserID := chi.URLParam(r, "userID")

	var req domain.UpdateMemberRoleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if err := h.validator.Struct(req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}

	if err := h.usecase.UpdateMemberRole(r.Context(), actorID, tenantID, targetUserID, &req); err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Role updated"})
}

func (h *TenantHandler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	actorID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")
	targetUserID := chi.URLParam(r, "userID")

	if err := h.usecase.RemoveMember(r.Context(), actorID, tenantID, targetUserID); err != nil {
		h.handleError(w, r, err)
		return
	}

	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Member removed"})
}

func (h *TenantHandler) CreateInvitation(w http.ResponseWriter, r *http.Request) {
	actorID := middleware.GetUserID(r.Context())
	tenantID := chi.URLParam(r, "tenantID")
	var req domain.CreateInvitationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Dữ liệu lời mời không hợp lệ")
		return
	}
	if err := h.validator.Struct(req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Email và vai trò là bắt buộc")
		return
	}
	invitation, err := h.usecase.CreateInvitation(r.Context(), actorID, tenantID, &req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, invitation)
}

func (h *TenantHandler) ListInvitations(w http.ResponseWriter, r *http.Request) {
	invitations, err := h.usecase.ListInvitations(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, invitations)
}

func (h *TenantHandler) RevokeInvitation(w http.ResponseWriter, r *http.Request) {
	err := h.usecase.RevokeInvitation(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"), chi.URLParam(r, "invitationID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *TenantHandler) AcceptInvitation(w http.ResponseWriter, r *http.Request) {
	var req domain.AcceptInvitationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Lời mời không hợp lệ")
		return
	}
	member, err := h.usecase.AcceptInvitation(r.Context(), middleware.GetUserID(r.Context()), middleware.GetUserEmail(r.Context()), req.Token)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, member)
}

func (h *TenantHandler) TransferOwnership(w http.ResponseWriter, r *http.Request) {
	var req domain.TransferOwnershipRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Dữ liệu chuyển quyền không hợp lệ")
		return
	}
	if err := h.validator.Struct(req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Thiếu thành viên nhận quyền")
		return
	}
	if err := h.usecase.TransferOwnership(r.Context(), middleware.GetUserID(r.Context()), chi.URLParam(r, "tenantID"), &req); err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Đã chuyển quyền sở hữu workspace"})
}

// --- Error mapping ---

func (h *TenantHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usecase.ErrTenantNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, usecase.ErrPermissionDenied):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, usecase.ErrMemberExists):
		response.Error(w, r, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, usecase.ErrCannotRemoveOwner):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, usecase.ErrInvalidProfile):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, usecase.ErrInvalidRole):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, usecase.ErrInvalidInvitation):
		response.Error(w, r, http.StatusBadRequest, "INVITATION_INVALID", "Lời mời không hợp lệ hoặc đã hết hạn")
	case errors.Is(err, usecase.ErrInvitationExists):
		response.Error(w, r, http.StatusConflict, "INVITATION_EXISTS", "Email này đã có lời mời đang chờ")
	case errors.Is(err, usecase.ErrInvitationDelivery):
		response.Error(w, r, http.StatusServiceUnavailable, "INVITATION_DELIVERY_FAILED", "Chưa thể gửi email lời mời")
	case errors.Is(err, usecase.ErrOwnershipTransfer):
		response.Error(w, r, http.StatusConflict, "OWNERSHIP_TRANSFER_INVALID", "Không thể chuyển quyền sở hữu workspace")
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "An unexpected error occurred")
	}
}
