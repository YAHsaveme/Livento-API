package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

type JobHandler struct {
	usecase domain.GenerationJobUsecase
}

func NewJobHandler(u domain.GenerationJobUsecase) *JobHandler {
	return &JobHandler{usecase: u}
}

func (h *JobHandler) RegisterRoutes(r chi.Router) {
	// e.g. mounted at /api/v1/workspaces/{tenantID}/generation/jobs
	r.Post("/", h.SubmitJob)
	r.Get("/", h.ListJobs)
	r.Get("/{jobID}", h.GetJob)
}

// SubmitJob handles POST /
func (h *JobHandler) SubmitJob(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_TENANT", "tenantID is required in path")
		return
	}

	// In a real app, actorID comes from the JWT context.
	// For this plan, we hardcode or extract from a mock header.
	actorID := r.Header.Get("X-User-ID")
	if actorID == "" {
		actorID = "system"
	}

	var req domain.SubmitJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "could not parse request body")
		return
	}

	job, err := h.usecase.SubmitJob(r.Context(), tenantID, actorID, req)
	if err != nil {
		if errors.Is(err, domain.ErrGenerationUnavailable) {
			response.Error(w, r, http.StatusServiceUnavailable, "AI_GENERATION_UNAVAILABLE", "Tính năng tạo media đang tạm khóa vì AI Runtime hiện tại chưa công bố contract generation tương thích.")
			return
		}
		if errors.Is(err, domain.ErrBudgetLocked) {
			response.Error(w, r, http.StatusPaymentRequired, "BUDGET_LOCKED", "Ngân sách AI tháng này đã đạt giới hạn. Yêu cầu chưa được gửi tới AI Runtime.")
			return
		}
		if errors.Is(err, domain.ErrBudgetUnavailable) {
			response.Error(w, r, http.StatusServiceUnavailable, "BUDGET_SERVICE_UNAVAILABLE", "Chưa thể kiểm tra ngân sách AI. Vui lòng thử lại sau.")
			return
		}
		if errors.Is(err, domain.ErrJobAlreadyExists) {
			response.Error(w, r, http.StatusConflict, "JOB_EXISTS", err.Error())
			return
		}
		if errors.Is(err, domain.ErrValidation) {
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to submit generation job")
		return
	}

	response.JSON(w, r, http.StatusAccepted, job)
}

// GetJob handles GET /{jobID}
func (h *JobHandler) GetJob(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	jobID := chi.URLParam(r, "jobID")

	if tenantID == "" || jobID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_PARAMS", "tenantID and jobID are required")
		return
	}

	job, err := h.usecase.GetJob(r.Context(), tenantID, jobID)
	if err != nil {
		if errors.Is(err, domain.ErrJobNotFound) {
			response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "generation job not found")
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to retrieve job")
		return
	}

	response.JSON(w, r, http.StatusOK, job)
}

// ListJobs handles GET /
func (h *JobHandler) ListJobs(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_TENANT", "tenantID is required")
		return
	}

	filter := domain.ListJobsFilter{
		TenantID:  tenantID,
		SessionID: r.URL.Query().Get("session_id"),
		Status:    domain.GenerationJobStatus(r.URL.Query().Get("status")),
	}

	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil {
			filter.Limit = l
		}
	}
	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		if o, err := strconv.Atoi(offsetStr); err == nil {
			filter.Offset = o
		}
	}

	jobs, err := h.usecase.ListJobs(r.Context(), filter)
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list jobs")
		return
	}

	response.JSON(w, r, http.StatusOK, map[string]any{"jobs": jobs})
}
