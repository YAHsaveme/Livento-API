package http

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/livento/livento/pkg/response"
)

type accountExporter interface {
	ExportAccount(context.Context, string) (json.RawMessage, error)
}

func (h *AuthHandler) exportAccount(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.Query()) != 0 {
		response.Error(w, r, 400, "BAD_REQUEST", "Yêu cầu không hợp lệ.")
		return
	}
	u, ok := h.authUsecase.(accountExporter)
	if !ok {
		response.Error(w, r, 503, "UNAVAILABLE", "Xuất dữ liệu chưa sẵn sàng.")
		return
	}
	raw, err := u.ExportAccount(r.Context(), bearerToken(r))
	if err != nil {
		h.verificationError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="livento-account-data.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}
