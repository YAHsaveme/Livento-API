package httpdelivery

import (
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/response"
	"net/http"
)

func (h *TikTokHandler) ListVideos(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	result, err := h.usecase.ListVideos(r.Context(), tenant, chi.URLParam(r, "connectionID"), r.URL.Query().Get("cursor"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}
func (h *TikTokHandler) QueryVideos(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.TikTokVideoQuery
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Yêu cầu video không hợp lệ.")
		return
	}
	result, err := h.usecase.QueryVideos(r.Context(), tenant, chi.URLParam(r, "connectionID"), req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}
