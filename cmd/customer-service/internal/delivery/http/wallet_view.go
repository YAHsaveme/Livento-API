package httpdelivery

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// WithWalletReader installs the balance source of GET /api/v1/workspaces/{tenantID}/wallet.
// Without it the route answers 503 WALLET_UNAVAILABLE.
func (h *Handler) WithWalletReader(r domain.WalletReader) *Handler {
	h.wallet = r
	return h
}

func (h *Handler) registerWallet(router chi.Router) {
	router.Route("/api/v1/workspaces/{tenantID}/wallet", func(r chi.Router) {
		r.Use(customerJSONErrors)
		r.Use(middleware.Auth(h.jwt))
		r.Use(middleware.WorkspaceContext)
		r.Get("/", h.walletView)
	})
}

type walletResponse struct {
	LiveMinutes domain.WalletKindView `json:"live_minutes"`
	PhotoUnits  domain.WalletKindView `json:"photo_units"`
	VideoUnits  domain.WalletKindView `json:"video_units"`
}

// walletView answers the caller's workspace balances. It fails closed: if the balances cannot be read the answer is
// 503 WALLET_UNAVAILABLE, never zeros.
func (h *Handler) walletView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var view domain.WalletView
	var err error = domain.ErrUnitsUnavailable
	if h.wallet != nil {
		view, err = h.wallet.WalletView(r.Context(), chi.URLParam(r, "tenantID"))
	}
	if err != nil {
		response.Error(w, r, http.StatusServiceUnavailable, "WALLET_UNAVAILABLE", "Chưa đọc được số dư lúc này. Vui lòng thử lại sau.")
		return
	}
	response.JSON(w, r, http.StatusOK, walletResponse{LiveMinutes: view.LiveMinutes, PhotoUnits: view.PhotoUnits, VideoUnits: view.VideoUnits})
}
