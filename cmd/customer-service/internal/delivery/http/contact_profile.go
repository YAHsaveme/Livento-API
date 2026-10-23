package httpdelivery

import (
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
	"net/http"
)

func (h *Handler) contactProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in *domain.ContactInput
	if r.Method == http.MethodPut {
		in = &domain.ContactInput{}
		if decodeJSON(w, r, in) != nil {
			response.Error(w, r, 400, "VALIDATION_ERROR", "Thông tin liên hệ không hợp lệ")
			return
		}
	}
	out, err := h.usecase.ContactProfile(r.Context(), middleware.GetUserID(r.Context()), in)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, 200, out)
}
