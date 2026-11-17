package http

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

type merchantDraftsRequest struct {
	Drafts []usecase.MerchantDraft `json:"drafts"`
}

type merchantProductsRequest struct {
	ProductIDs []string `json:"product_ids"`
}

type merchantApprovalRequest struct {
	ProductIDs []string          `json:"product_ids"`
	VersionIDs map[string]string `json:"version_ids"`
}

func (h *AIRuntimeHandler) CreateMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := h.merchantPreparation.Create(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, result)
}

func (h *AIRuntimeHandler) GetMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := h.merchantPreparation.Get(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) SaveMerchantDrafts(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req merchantDraftsRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	if err := usecase.ValidateMerchantDrafts(req.Drafts); err != nil {
		h.writeError(w, r, err)
		return
	}
	result, err := h.merchantPreparation.SaveDrafts(r.Context(), tenantID, sessionID, req.Drafts)
	if err != nil {
		if !h.writeScriptSaveError(w, r, err) {
			h.writeError(w, r, err)
		}
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) SubmitMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req merchantProductsRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := h.merchantPreparation.Submit(r.Context(), tenantID, sessionID, req.ProductIDs)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) ApproveMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, actorID, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	var req merchantApprovalRequest
	if err := decodeRuntimeJSON(r, &req, false); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := h.merchantPreparation.Approve(r.Context(), tenantID, sessionID, actorID, req.ProductIDs, req.VersionIDs)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *AIRuntimeHandler) BindMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := h.merchantPreparation.Bind(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

// GetPrepareCheck reports, without side effects, whether preparing the stream would succeed now.
func (h *AIRuntimeHandler) GetPrepareCheck(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	checker, supported := h.merchantPreparation.(usecase.MerchantPrepareChecker)
	if !supported {
		response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "prepare check unavailable")
		return
	}
	report, err := checker.PrepareCheck(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, report)
}

// scriptRuntimeCodes are Runtime authoring outcomes that must reach the client
// with their own code instead of a generic upstream error.
var scriptRuntimeCodes = map[string]struct {
	status  int
	message string
}{
	"stale_revision":         {http.StatusConflict, "kịch bản đã thay đổi, tải lại trước khi thao tác"},
	"illegal_transition":     {http.StatusConflict, "kịch bản đang ở trạng thái không cho phép thao tác này"},
	"idempotency_conflict":   {http.StatusConflict, "yêu cầu trùng khóa nhưng khác nội dung"},
	"part_facts_changed":     {http.StatusConflict, "thông tin sản phẩm đã thay đổi, cần soạn lại"},
	"part_brief_unavailable": {http.StatusConflict, "chưa có ý định gốc của phần này, hãy chọn nhắc lại hoặc giới thiệu"},
	"invalid_parts":          {http.StatusBadRequest, "danh sách phần lời thoại không hợp lệ"},
}

// writeScriptRuntimeError maps those outcomes to SCRIPT_<CODE> and keeps the
// upstream code in the message. Returns false for anything else.
func writeScriptRuntimeError(w http.ResponseWriter, r *http.Request, err error) bool {
	var runtimeErr *usecase.AIRuntimeHTTPError
	if !errors.As(err, &runtimeErr) || runtimeErr.StatusCode < 400 || runtimeErr.StatusCode >= 500 {
		return false
	}
	for _, code := range []string{"stale_revision", "illegal_transition", "idempotency_conflict", "part_facts_changed", "part_brief_unavailable", "invalid_parts"} {
		if strings.Contains(runtimeErr.Detail, code) {
			info := scriptRuntimeCodes[code]
			response.Error(w, r, info.status, "SCRIPT_"+strings.ToUpper(code), code+": "+info.message)
			return true
		}
	}
	return false
}

func (h *AIRuntimeHandler) writeScriptSaveError(w http.ResponseWriter, r *http.Request, err error) bool {
	return writeScriptRuntimeError(w, r, err)
}

type merchantGenerationCall func(usecase.MerchantPreparationManager, context.Context, string, string) (map[string]any, error)

func (h *AIRuntimeHandler) merchantGeneration(w http.ResponseWriter, r *http.Request, status int, call merchantGenerationCall) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	if h.merchantPreparation == nil {
		response.Error(w, r, http.StatusServiceUnavailable, "MERCHANT_PREPARATION_DISABLED", "merchant preparation is not configured")
		return
	}
	result, err := call(h.merchantPreparation, r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeGenerationError(w, r, err)
		return
	}
	response.JSON(w, r, status, result)
}

// writeGenerationError keeps the HTTP status mapping but never forwards raw
// Runtime detail or transport errors to the client.
func (h *AIRuntimeHandler) writeGenerationError(w http.ResponseWriter, r *http.Request, err error) {
	const unavailable = "Dịch vụ soạn kịch bản tạm thời chưa phản hồi, thử lại sau"
	if writeScriptRuntimeError(w, r, err) {
		return
	}
	var runtimeErr *usecase.AIRuntimeHTTPError
	switch {
	case errors.As(err, &runtimeErr):
		code := runtimeErr.StatusCode
		switch {
		case code == http.StatusBadRequest || code == http.StatusUnprocessableEntity:
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Yêu cầu soạn kịch bản không hợp lệ")
		case code == http.StatusNotFound:
			response.Error(w, r, http.StatusNotFound, "AI_RUNTIME_NOT_FOUND", "Không tìm thấy kịch bản hoặc tiến trình soạn")
		case code == http.StatusConflict:
			response.Error(w, r, http.StatusConflict, "AI_RUNTIME_INVALID_STATE", "Kịch bản đang ở trạng thái không cho phép thao tác này")
		case code >= 400 && code <= 599 && code != http.StatusUnauthorized && code != http.StatusForbidden:
			response.Error(w, r, code, "AI_RUNTIME_UPSTREAM_ERROR", unavailable)
		default:
			response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_UPSTREAM_ERROR", unavailable)
		}
	case errors.Is(err, domain.ErrMerchantGenerationLimit):
		response.Error(w, r, http.StatusTooManyRequests, "SCRIPT_GENERATION_LIMIT", "Phiên này đã hết lượt AI soạn kịch bản. Kịch bản đã tạo vẫn được giữ để bạn xem, chỉnh sửa và sử dụng.")
	case errors.Is(err, domain.ErrMerchantPartGenerationLimit):
		response.Error(w, r, http.StatusTooManyRequests, "SCRIPT_PART_GENERATION_LIMIT", "Phiên này đã hết lượt AI soạn lại từng phần. Nội dung đang có vẫn được giữ để bạn xem, chỉnh sửa và sử dụng.")
	case errors.Is(err, domain.ErrMerchantPartFailureLimit):
		response.Error(w, r, http.StatusTooManyRequests, "SCRIPT_PART_FAILURE_LIMIT", "Phần này đã thử viết lại nhiều lần nhưng chưa được. Các lần thất bại không bị tính lượt; nội dung đang có vẫn được giữ để bạn xem, chỉnh sửa và sử dụng.")
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrAIRuntimeInvalidTransition),
		errors.Is(err, domain.ErrAIRuntimeSessionNotFound), errors.Is(err, domain.ErrAIRuntimeUnavailable):
		h.writeError(w, r, err)
	default:
		response.Error(w, r, http.StatusBadGateway, "AI_RUNTIME_UPSTREAM_ERROR", unavailable)
	}
}

func (h *AIRuntimeHandler) RegenerateMerchantPart(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusAccepted, func(manager usecase.MerchantPreparationManager, ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
		part, ok := manager.(usecase.MerchantPartPreparationManager)
		if !ok {
			return nil, domain.ErrAIRuntimeUnavailable
		}
		var req usecase.MerchantPartRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return nil, domain.ErrValidation
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return nil, domain.ErrValidation
		}
		return part.RegeneratePart(ctx, tenantID, sessionID, req)
	})
}
func (h *AIRuntimeHandler) GetMerchantPartWorkflow(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, func(manager usecase.MerchantPreparationManager, ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
		part, ok := manager.(usecase.MerchantPartPreparationManager)
		if !ok {
			return nil, domain.ErrAIRuntimeUnavailable
		}
		return part.GetPartWorkflow(ctx, tenantID, sessionID, chi.URLParam(r, "productID"), chi.URLParam(r, "workflowID"))
	})
}

func (h *AIRuntimeHandler) GenerateMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusAccepted, usecase.MerchantPreparationManager.StartGeneration)
}

func (h *AIRuntimeHandler) GetMerchantAuthoringPolicy(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, func(manager usecase.MerchantPreparationManager, ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
		policy, ok := manager.(usecase.MerchantAuthoringPolicyManager)
		if !ok {
			return nil, domain.ErrAIRuntimeUnavailable
		}
		return policy.GetAuthoringPolicy(ctx, tenantID, sessionID)
	})
}

func (h *AIRuntimeHandler) GetMerchantGeneration(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, usecase.MerchantPreparationManager.GetGeneration)
}

func (h *AIRuntimeHandler) CancelMerchantGeneration(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, usecase.MerchantPreparationManager.CancelGeneration)
}
