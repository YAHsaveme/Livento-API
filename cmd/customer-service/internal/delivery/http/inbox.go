package httpdelivery

import (
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
	"io"
	"net/http"
	"strconv"
)

func inboxEnabled(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if !config.GetEnvBool("LIVENTO_NOTIFICATION_INBOX_ENABLED", false) {
		response.Error(w, r, 503, "INBOX_DISABLED", "Thông báo trong ứng dụng chưa được bật.")
		return false
	}
	return true
}
func (h *Handler) listInbox(w http.ResponseWriter, r *http.Request) {
	if !inboxEnabled(w, r) {
		return
	}
	q := r.URL.Query()
	limit := 25
	for key, values := range q {
		if (key != "limit" && key != "cursor") || len(values) != 1 {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	if q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	data, err := h.usecase.ListInbox(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), limit, q.Get("cursor"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, 200, data)
}
func (h *Handler) readInbox(w http.ResponseWriter, r *http.Request) {
	if !inboxEnabled(w, r) {
		return
	}
	if len(r.URL.Query()) != 0 || r.ContentLength > 0 {
		h.handleError(w, r, domain.ErrInvalidInput)
		return
	}
	if r.Body != nil {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1))
		if err != nil || len(body) != 0 {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	data, err := h.usecase.ReadInbox(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "notificationID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, 200, data)
}
