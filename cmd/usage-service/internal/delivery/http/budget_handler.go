package httpdelivery

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

const maxBudgetRequestBytes = 32 << 10

type BudgetApplication interface {
	Evaluate(context.Context, domain.BudgetEvaluationRequest) (domain.BudgetDecision, error)
	Release(context.Context, string, string, string) error
	GetPolicy(context.Context, string) (domain.BudgetPolicy, error)
	UpdatePolicy(context.Context, domain.BudgetPolicyUpdate) (domain.BudgetPolicy, error)
	GetSummary(context.Context, string) (domain.BudgetSummary, error)
}

type BudgetHandler struct {
	service        BudgetApplication
	internalSecret string
}

func NewBudgetHandler(service BudgetApplication, internalSecret string) *BudgetHandler {
	return &BudgetHandler{service: service, internalSecret: strings.TrimSpace(internalSecret)}
}

func (h *BudgetHandler) GetPolicy(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.authorizeTenant(w, r)
	if !ok {
		return
	}
	policy, err := h.service.GetPolicy(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, policyDTO(policy))
}

func (h *BudgetHandler) GetSummary(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.authorizeTenant(w, r)
	if !ok {
		return
	}
	summary, err := h.service.GetSummary(r.Context(), tenantID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, summaryDTO(summary))
}

func (h *BudgetHandler) UpdatePolicy(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := h.authorizeTenant(w, r)
	if !ok {
		return
	}
	role := middleware.GetTenantRole(r.Context())
	if role != "owner" && role != "admin" {
		response.Error(w, r, http.StatusForbidden, "BUDGET_POLICY_FORBIDDEN", "Chỉ chủ sở hữu hoặc quản trị viên được thay đổi chính sách ngân sách.")
		return
	}
	var input updateBudgetPolicyDTO
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BUDGET_POLICY_INVALID", "Dữ liệu chính sách ngân sách không hợp lệ.")
		return
	}
	limit, err := domain.ParseUSD(input.MonthlyLimitUSD)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "BUDGET_POLICY_INVALID", "Hạn mức ngân sách USD không hợp lệ.")
		return
	}
	policy, err := h.service.UpdatePolicy(r.Context(), domain.BudgetPolicyUpdate{
		TenantID: tenantID, Enabled: input.Enabled, MonthlyLimit: limit,
		DowngradeThresholdBPS: input.DowngradeThresholdBPS, LockThresholdBPS: input.LockThresholdBPS,
		ReservationTTLSeconds: input.ReservationTTLSeconds, DowngradeProfile: input.DowngradeProfile.domainProfile(),
		ExpectedVersion: input.ExpectedVersion, UpdatedBy: middleware.GetUserID(r.Context()),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, policyDTO(policy))
}

func (h *BudgetHandler) Evaluate(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var input evaluateBudgetRequestDTO
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BUDGET_EVALUATION_INVALID", "Yêu cầu đánh giá ngân sách không hợp lệ.")
		return
	}
	request, err := input.domainRequest()
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "BUDGET_EVALUATION_INVALID", err.Error())
		return
	}
	decision, err := h.service.Evaluate(r.Context(), request)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, decisionDTO(decision))
}

func (h *BudgetHandler) Release(w http.ResponseWriter, r *http.Request) {
	if !h.authorizeInternal(w, r) {
		return
	}
	var input releaseBudgetRequestDTO
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BUDGET_RELEASE_INVALID", "Yêu cầu giải phóng ngân sách không hợp lệ.")
		return
	}
	if err := h.service.Release(r.Context(), input.TenantID, chi.URLParam(r, "requestID"), input.Reason); err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]string{"status": "released"})
}

func (h *BudgetHandler) authorizeTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if tenantID == "" || !middleware.HasTenant(r.Context(), tenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_ACCESS_DENIED", "Bạn không có quyền truy cập không gian làm việc này.")
		return "", false
	}
	return tenantID, true
}

func (h *BudgetHandler) authorizeInternal(w http.ResponseWriter, r *http.Request) bool {
	if h.internalSecret == "" {
		response.Error(w, r, http.StatusServiceUnavailable, "INTERNAL_AUTH_NOT_CONFIGURED", "Xác thực dịch vụ nội bộ chưa được cấu hình.")
		return false
	}
	provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(h.internalSecret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "INTERNAL_AUTH_INVALID", "Thông tin xác thực dịch vụ nội bộ không hợp lệ.")
		return false
	}
	return true
}

func (h *BudgetHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrBudgetInvalid):
		response.Error(w, r, http.StatusBadRequest, "BUDGET_POLICY_INVALID", err.Error())
	case errors.Is(err, domain.ErrBudgetPolicyNotFound):
		response.Error(w, r, http.StatusNotFound, "BUDGET_POLICY_NOT_FOUND", "Không tìm thấy chính sách ngân sách.")
	case errors.Is(err, domain.ErrBudgetVersionConflict):
		response.Error(w, r, http.StatusConflict, "BUDGET_POLICY_VERSION_CONFLICT", "Chính sách đã được cập nhật ở nơi khác. Vui lòng tải lại dữ liệu.")
	case errors.Is(err, domain.ErrBudgetRequestConflict):
		response.Error(w, r, http.StatusConflict, "BUDGET_REQUEST_CONFLICT", "Mã yêu cầu đã được dùng với nội dung khác.")
	default:
		response.Error(w, r, http.StatusInternalServerError, "BUDGET_INTERNAL_ERROR", "Không thể xử lý chính sách ngân sách lúc này.")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBudgetRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain exactly one JSON object")
	}
	return nil
}
