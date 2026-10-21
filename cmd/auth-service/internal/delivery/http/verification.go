package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

func registerVerificationRoutes(r chi.Router, h *AuthHandler) {
	r.With(httprate.LimitByIP(3, time.Minute)).Get("/me/export", h.exportAccount)
	r.Get("/legal-version", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, r, 200, map[string]string{"version": usecase.CurrentLegalVersion})
	})
	r.With(httprate.LimitByIP(5, time.Minute)).Post("/me/verification", h.requestVerification)
	r.With(httprate.LimitByIP(10, time.Minute)).Post("/me/verify-email", h.verifyEmail)
	r.With(httprate.LimitByIP(10, time.Minute)).Post("/me/legal-consent", h.acceptLegal)
}
func (h *AuthHandler) verificationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usecase.ErrVerificationThrottled):
		w.Header().Set("Retry-After", "60")
		response.Error(w, r, 429, "VERIFICATION_THROTTLED", "Vui lòng chờ một phút trước khi yêu cầu mã mới.")
	case errors.Is(err, usecase.ErrVerificationCode):
		response.Error(w, r, 400, "INVALID_VERIFICATION_CODE", "Mã không đúng hoặc đã hết hạn.")
	case errors.Is(err, usecase.ErrLegalConsent):
		response.Error(w, r, 400, "LEGAL_CONSENT_REQUIRED", "Vui lòng đồng ý với phiên bản điều khoản hiện hành.")
	default:
		h.meError(w, r, err, "Không thể xác minh tài khoản lúc này.")
	}
}
func (h *AuthHandler) requestVerification(w http.ResponseWriter, r *http.Request) {
	u, ok := h.authUsecase.(usecase.VerificationUsecase)
	if !ok {
		response.Error(w, r, 503, "UNAVAILABLE", "Xác minh chưa sẵn sàng.")
		return
	}
	if err := u.RequestVerification(r.Context(), bearerToken(r)); err != nil {
		h.verificationError(w, r, err)
		return
	}
	response.JSON(w, r, 202, map[string]string{"status": "accepted"})
}
func (h *AuthHandler) verifyEmail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil {
		response.Error(w, r, 400, "BAD_REQUEST", "Yêu cầu không hợp lệ.")
		return
	}
	u, ok := h.authUsecase.(usecase.VerificationUsecase)
	if !ok {
		response.Error(w, r, 503, "UNAVAILABLE", "Xác minh chưa sẵn sàng.")
		return
	}
	tokens, err := u.VerifyEmail(r.Context(), bearerToken(r), req.Code)
	if err != nil {
		h.verificationError(w, r, err)
		return
	}
	h.writeTokenResponse(w, r, tokens, true, false)
}
func (h *AuthHandler) acceptLegal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) != nil {
		response.Error(w, r, 400, "BAD_REQUEST", "Yêu cầu không hợp lệ.")
		return
	}
	u, ok := h.authUsecase.(usecase.VerificationUsecase)
	if !ok {
		response.Error(w, r, 503, "UNAVAILABLE", "Xác minh chưa sẵn sàng.")
		return
	}
	tokens, err := u.AcceptLegal(r.Context(), bearerToken(r), req.Version)
	if err != nil {
		h.verificationError(w, r, err)
		return
	}
	h.writeTokenResponse(w, r, tokens, true, false)
}
