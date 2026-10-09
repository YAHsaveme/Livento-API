package http

import (
	"context"
	"net/http"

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
	result, err := h.merchantPreparation.SaveDrafts(r.Context(), tenantID, sessionID, req.Drafts)
	if err != nil {
		h.writeError(w, r, err)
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
		h.writeError(w, r, err)
		return
	}
	response.JSON(w, r, status, result)
}

func (h *AIRuntimeHandler) GenerateMerchantPreparation(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusAccepted, usecase.MerchantPreparationManager.StartGeneration)
}

func (h *AIRuntimeHandler) GetMerchantGeneration(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, usecase.MerchantPreparationManager.GetGeneration)
}

func (h *AIRuntimeHandler) CancelMerchantGeneration(w http.ResponseWriter, r *http.Request) {
	h.merchantGeneration(w, r, http.StatusOK, usecase.MerchantPreparationManager.CancelGeneration)
}
