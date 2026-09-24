package httpdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type IngestionUsecase interface {
	IngestChatMessage(ctx context.Context, req domain.ChatMessageRequest) (*domain.IngestionResult, error)
	RequestMediaJob(ctx context.Context, req domain.MediaJobRequest) (*domain.IngestionResult, error)
}

type IngestionHandler struct {
	usecase IngestionUsecase
}

func NewIngestionHandler(r chi.Router, ingestionUsecase IngestionUsecase, jwtCfg config.JWTConfig) {
	h := &IngestionHandler{usecase: ingestionUsecase}

	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(jwtCfg))
		r.Post("/chat/messages", h.IngestChatMessage)
		r.Post("/scripts/media-jobs", h.RequestMediaJob)
	})
}

func (h *IngestionHandler) IngestChatMessage(w http.ResponseWriter, r *http.Request) {
	var req domain.ChatMessageRequest
	if err := decodeIngestionJSON(w, r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if !middleware.HasTenant(r.Context(), req.TenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền gửi bình luận cho không gian làm việc này")
		return
	}

	result, err := h.usecase.IngestChatMessage(r.Context(), req)
	if err != nil {
		writeIngestionUsecaseError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Duplicate {
		status = http.StatusOK
	}
	response.JSON(w, r, status, result)
}

func (h *IngestionHandler) RequestMediaJob(w http.ResponseWriter, r *http.Request) {
	var req domain.MediaJobRequest
	if err := decodeIngestionJSON(w, r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if !middleware.HasTenant(r.Context(), req.TenantID) {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền tạo nội dung cho không gian làm việc này")
		return
	}

	result, err := h.usecase.RequestMediaJob(r.Context(), req)
	if err != nil {
		writeIngestionUsecaseError(w, r, err)
		return
	}

	status := http.StatusAccepted
	if result.Duplicate {
		status = http.StatusOK
	}
	response.JSON(w, r, status, result)
}

func decodeIngestionJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if !utf8.Valid(body) {
		return fmt.Errorf("request body must be valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeIngestionUsecaseError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, domain.ErrCommentIdempotencyConflict) {
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error())
		return
	}
	if usecase.IsValidationError(err) {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	if errors.Is(err, context.Canceled) {
		response.Error(w, r, http.StatusRequestTimeout, "REQUEST_CANCELED", "request canceled")
		return
	}
	response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "ingestion failed")
}
