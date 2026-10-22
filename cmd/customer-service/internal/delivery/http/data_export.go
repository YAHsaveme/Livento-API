package httpdelivery

import (
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
	"net/http"
)

func (h *Handler) exportWorkspace(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k, v := range q {
		if (k != "resource" && k != "after") || len(v) != 1 {
			h.handleError(w, r, domain.ErrInvalidInput)
			return
		}
	}
	page, err := h.usecase.ExportWorkspace(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), q.Get("resource"), q.Get("after"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response.JSON(w, r, 200, page)
}
