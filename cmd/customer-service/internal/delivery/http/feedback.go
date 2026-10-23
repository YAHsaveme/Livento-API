package httpdelivery

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// Existing auth/workspace middleware uses plain-text denials. These JSON-only
// routes keep the same authorization checks and give clients stable error codes.
func customerJSONErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&customerErrorWriter{ResponseWriter: w, request: r}, r)
	})
}

type customerErrorWriter struct {
	http.ResponseWriter
	request *http.Request
	denied  bool
}

func (w *customerErrorWriter) WriteHeader(status int) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		w.denied = true
		code, message := "UNAUTHORIZED", "Bạn cần đăng nhập để tiếp tục"
		if status == http.StatusForbidden {
			code, message = "FORBIDDEN", "Bạn không có quyền truy cập dữ liệu này"
		}
		response.Error(w.ResponseWriter, w.request, status, code, message)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *customerErrorWriter) Write(body []byte) (int, error) {
	if w.denied {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (h *Handler) submitFeedback(w http.ResponseWriter, r *http.Request) {
	var in domain.FeedbackInput
	if decodeJSON(w, r, &in) != nil {
		response.Error(w, r, 400, "VALIDATION_ERROR", "Góp ý không hợp lệ (nội dung 2–4000 ký tự, điểm 1–5)")
		return
	}
	out, created, err := h.usecase.SubmitFeedback(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), r.Header.Get("Idempotency-Key"), in)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	response.JSON(w, r, status, out)
}
