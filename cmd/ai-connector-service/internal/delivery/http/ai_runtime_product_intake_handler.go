package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// SetProductIntake wires the product-intake routes (LIVENTO_PRODUCT_INTAKE_ENABLED). Unset (the default) every route answers 404.
func (h *AIRuntimeHandler) SetProductIntake(svc *usecase.ProductIntakeService) {
	if h != nil {
		h.intake = svc
	}
}

// Same roles that may write products and approve claims (ai-host-service product routes): a claim is what the AI may say.
var intakeRoles = map[string]bool{"owner": true, "admin": true}

const (
	intakeExtractBodyLimit = 128 << 10 // 20 000 characters, up to 4 bytes each, plus JSON
	intakeCommitBodyLimit  = 256 << 10 // 40 facts of up to 500 characters plus flags
)

// registerProductIntakeRoutes is mounted by RegisterRoutes, so the one public path is
// /api/v1/workspaces/{tenantID}/ai-runtime/products/{productID}/intake/{extract,commit} (the existing nginx /ai-runtime rule
// routes it to this service; /workspaces/*/products/* stays with ai-host-service).
func (h *AIRuntimeHandler) registerProductIntakeRoutes(r chi.Router) {
	r.Post("/extract", h.ExtractProductIntake)
	r.Post("/commit", h.CommitProductIntake)
}

// intakeGate: flag off => 404 before anything else, then identity, then role.
func (h *AIRuntimeHandler) intakeGate(w http.ResponseWriter, r *http.Request) (tenantID, actorID string, ok bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.intake == nil {
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Không tìm thấy.")
		return "", "", false
	}
	tenantID, ok = runtimeTenantIdentity(w, r)
	if !ok {
		return "", "", false
	}
	if !intakeRoles[middleware.GetTenantRole(r.Context())] {
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "Chỉ chủ hoặc quản trị viên workspace được thêm thông tin sản phẩm.")
		return "", "", false
	}
	return tenantID, strings.TrimSpace(middleware.GetUserID(r.Context())), true
}

// decodeIntake reads exactly one JSON value, refuses unknown fields, and tells "too big" (413) from "malformed" (400).
func decodeIntake(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(dst)
	if err == nil {
		if extra := decoder.Decode(&struct{}{}); !errors.Is(extra, io.EOF) {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			response.Error(w, r, http.StatusRequestEntityTooLarge, "INTAKE_TOO_LARGE", "Dữ liệu gửi lên quá lớn.")
			return false
		}
		response.Error(w, r, http.StatusBadRequest, "INTAKE_INVALID", "Dữ liệu gửi lên không hợp lệ.")
		return false
	}
	return true
}

func (h *AIRuntimeHandler) ExtractProductIntake(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.intakeGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if !decodeIntake(w, r, &in, intakeExtractBodyLimit) {
		return
	}
	out, err := h.intake.Extract(r.Context(), tenantID, chi.URLParam(r, "productID"), in.Text)
	if err != nil {
		writeIntakeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, out)
}

func (h *AIRuntimeHandler) CommitProductIntake(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.intakeGate(w, r)
	if !ok {
		return
	}
	var in struct {
		Facts []domain.IntakeCommitFact `json:"facts"`
	}
	if !decodeIntake(w, r, &in, intakeCommitBodyLimit) {
		return
	}
	out, err := h.intake.Commit(r.Context(), tenantID, chi.URLParam(r, "productID"), actorID, in.Facts)
	if err != nil {
		writeIntakeError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, out)
}

// writeIntakeError answers with the stable code; anything else is an opaque 500 (no internals, no merchant text).
func writeIntakeError(w http.ResponseWriter, r *http.Request, err error) {
	var ie *usecase.ProductIntakeError
	if !errors.As(err, &ie) {
		response.Error(w, r, http.StatusInternalServerError, "INTAKE_ERROR", "Chưa xử lý được. Hãy thử lại.")
		return
	}
	detail := map[string]any{"code": ie.Code, "message": ie.Message}
	if ie.RetryAfter > 0 {
		// Both the header and the JSON field, so the Studio can say "thử lại sau N phút".
		secs := int(ie.RetryAfter.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		detail["retry_after_s"] = secs
	}
	if len(ie.Indexes) > 0 {
		detail["indexes"] = ie.Indexes // the facts the Studio must ask the owner to confirm (or fix)
	}
	if len(ie.Phrases) > 0 {
		detail["phrases"] = ie.Phrases
	}
	if len(detail) == 2 {
		response.Error(w, r, ie.Status, ie.Code, ie.Message)
		return
	}
	// Same envelope as response.Error plus the extra fields.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(ie.Status)
	body := map[string]any{"success": false, "error": detail}
	if requestID := middleware.GetRequestID(r.Context()); requestID != "" {
		body["request_id"] = requestID
	}
	_ = json.NewEncoder(w).Encode(body)
}
