package httpdelivery

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type Handler struct {
	usecase        *usecase.CustomerUsecase
	jwt            config.JWTConfig
	internalSecret string
	orderAdmin     *usecase.OrderAdmin
	media          *usecase.MediaOrders
	wallet         domain.WalletReader
	finance        *usecase.Finance
	financeSession admincommand.SessionCheck
	receipts       *usecase.Receipts
}

func NewHandler(customerUsecase *usecase.CustomerUsecase, jwt config.JWTConfig, internalSecret ...string) *Handler {
	secret := ""
	if len(internalSecret) > 0 {
		secret = strings.TrimSpace(internalSecret[0])
	}
	return &Handler{usecase: customerUsecase, jwt: jwt, internalSecret: secret}
}

func (h *Handler) RegisterRoutes(router chi.Router) {
	router.Route("/api/v1/customer", func(router chi.Router) {
		router.Get("/payments/capabilities", h.PaymentCapabilities)
		router.Get("/plans", h.ListPlans)
		router.Get("/topups", h.ListTopups)
		router.Get("/plans/catalog", h.GetPlanCatalog)
		router.With(httprate.LimitByIP(5, 10*time.Minute)).Post("/inquiries", h.CreateInquiry)
		router.With(httprate.LimitByIP(12, time.Minute)).Post("/support/conversations", h.StartConversation)
		router.With(httprate.LimitByIP(20, time.Minute)).Post("/support/conversations/{conversationID}/messages", h.ReplyConversation)
		router.With(httprate.LimitByIP(120, time.Minute)).Post("/payments/momo/ipn", h.MoMoIPN)
		router.With(httprate.LimitByIP(120, time.Minute)).Post("/payments/payos/webhook", h.PayOSWebhook)
	})

	router.With(customerJSONErrors, middleware.Auth(h.jwt)).Get("/api/v1/customer/profile/contact", h.contactProfile)
	router.With(customerJSONErrors, middleware.Auth(h.jwt)).Put("/api/v1/customer/profile/contact", h.contactProfile)
	router.Route("/api/v1/workspaces/{tenantID}/customer", func(router chi.Router) {
		router.Use(customerJSONErrors)
		router.Use(middleware.Auth(h.jwt))
		router.Use(middleware.WorkspaceContext)
		router.With(httprate.Limit(5, 10*time.Minute, httprate.WithKeyFuncs(func(r *http.Request) (string, error) { return middleware.GetUserID(r.Context()), nil }), httprate.WithLimitHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "600")
			response.Error(w, r, 429, "RATE_LIMITED", "Tối đa 5 góp ý trong 10 phút. Vui lòng thử lại sau.")
		}))).Post("/feedback", h.submitFeedback)
	})
	router.Route("/api/v1/workspaces/{tenantID}/billing", func(router chi.Router) {
		router.Use(middleware.Auth(h.jwt))
		router.Use(middleware.WorkspaceContext)
		router.Post("/checkout", h.CreateCheckout)
		router.Get("/orders", h.listPaymentOrders)
		router.With(httprate.LimitByIP(120, time.Minute)).Get("/data-export", h.exportWorkspace)
		router.Get("/orders/{orderID}/receipt", h.paymentReceipt)
		router.Get("/receipts", h.listReceipts)
		router.Get("/receipts/{receiptID}/pdf", h.receiptPDF)
		router.Get("/orders/{orderID}", h.GetPaymentOrder)
		router.Get("/subscription", h.GetSubscription)
		router.Get("/entitlements", h.GetSubscription)
	})

	router.Route("/api/v1/workspaces/{tenantID}/notifications", func(router chi.Router) {
		router.Use(middleware.Auth(h.jwt))
		router.Use(middleware.WorkspaceContext)
		router.Get("/", h.listInbox)
		router.Put("/{notificationID}/read", h.readInbox)
	})
	h.registerMediaOrders(router)
	h.registerWallet(router)
	router.With(h.requireInternal).Post("/internal/v1/entitlements/consume", h.ConsumeEntitlement)
	router.With(h.requireInternal).Post("/internal/v1/payments/orders/{orderID}/retry-credit", h.RetryCreditGrant)
	h.registerOrderAdmin(router)
	h.registerFinanceAdmin(router)
	h.registerReceipts(router)
	router.With(admincommand.RequireInternal).Post("/internal/v1/admin/workspaces/{tenantID}/business-profile", h.changeBusinessProfile)
	router.With(admincommand.RequireInternal).Post("/internal/v1/admin/support-cases/{caseID}/commands", h.supportCaseCommand)
}

func (h *Handler) PaymentCapabilities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	response.JSON(w, r, http.StatusOK, h.usecase.PaymentCapabilities())
}

// RetryCreditGrant resumes a parked Live Credit grant with the order's frozen key and payload.
func (h *Handler) RetryCreditGrant(w http.ResponseWriter, r *http.Request) {
	// The caller names the operator it acts for; the retry request is recorded with that name.
	operator := strings.TrimSpace(r.Header.Get("X-Livento-Operator"))
	if err := h.usecase.RetryCreditGrant(r.Context(), chi.URLParam(r, "orderID"), operator); err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, map[string]string{"status": "retry_scheduled"})
}

func (h *Handler) ConsumeEntitlement(w http.ResponseWriter, r *http.Request) {
	var input usecase.ConsumeEntitlementInput
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Entitlement request is invalid")
		return
	}
	result, err := h.usecase.ConsumeEntitlement(r.Context(), input)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *Handler) requireInternal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if h.internalSecret == "" ||
			subtle.ConstantTimeCompare([]byte(provided), []byte(h.internalSecret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Internal authentication failed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) ListPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := h.usecase.ListPlans(r.Context())
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, plans)
}

// ListTopups lists the credit-only packs (public, like the plans).
func (h *Handler) ListTopups(w http.ResponseWriter, r *http.Request) {
	plans, err := h.usecase.ListTopups(r.Context())
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, plans)
}

func (h *Handler) GetPlanCatalog(w http.ResponseWriter, r *http.Request) {
	catalog, err := h.usecase.GetPlanCatalog(r.Context())
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, catalog)
}

func (h *Handler) CreateInquiry(w http.ResponseWriter, r *http.Request) {
	var input usecase.InquiryInput
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Dữ liệu liên hệ không hợp lệ")
		return
	}
	inquiry, err := h.usecase.CreateInquiry(r.Context(), nil, input)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, inquiry)
}

func (h *Handler) StartConversation(w http.ResponseWriter, r *http.Request) {
	var input usecase.ConversationInput
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Tin nhắn không hợp lệ")
		return
	}
	session, err := h.usecase.StartConversation(r.Context(), nil, input)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, session)
}

func (h *Handler) ReplyConversation(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Message string `json:"message"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Tin nhắn không hợp lệ")
		return
	}
	session, err := h.usecase.ReplyConversation(
		r.Context(), chi.URLParam(r, "conversationID"),
		strings.TrimSpace(r.Header.Get("X-Support-Token")), input.Message,
	)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, session)
}

func (h *Handler) CreateCheckout(w http.ResponseWriter, r *http.Request) {
	var input usecase.CheckoutInput
	if err := decodeJSON(w, r, &input); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Yêu cầu thanh toán không hợp lệ")
		return
	}
	session, err := h.usecase.CreateCheckout(
		r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()),
		r.Header.Get("Idempotency-Key"), input,
	)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, session)
}

func (h *Handler) GetPaymentOrder(w http.ResponseWriter, r *http.Request) {
	order, err := h.usecase.GetPaymentOrder(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "orderID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, order)
}

func (h *Handler) GetSubscription(w http.ResponseWriter, r *http.Request) {
	subscription, err := h.usecase.GetSubscription(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, subscription)
}

func (h *Handler) MoMoIPN(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid callback")
		return
	}
	if _, err := h.usecase.HandleMoMoCallback(r.Context(), payload); err != nil {
		h.handleError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PayOSWebhook receives PayOS payment notifications. A correctly signed callback that matches no
// order (the provider's registration probe) is acknowledged with 200 and has no effect.
func (h *Handler) PayOSWebhook(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid callback")
		return
	}
	if _, err := h.usecase.HandleCallback(r.Context(), domain.PaymentProviderPayOS, payload); err != nil {
		if errors.Is(err, domain.ErrIgnoredCallback) {
			response.JSON(w, r, http.StatusOK, map[string]string{"status": "ignored"})
			return
		}
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrPlanChanged):
		response.Error(w, r, http.StatusConflict, "PLAN_CHANGED", "Thông tin gói vừa thay đổi. Vui lòng tải lại gói và thử thanh toán.")
	case errors.Is(err, domain.ErrFeedbackConflict):
		response.Error(w, r, 409, "IDEMPOTENCY_CONFLICT", "Khóa retry đã dùng cho góp ý khác")
	case errors.Is(err, domain.ErrFeedbackRate):
		w.Header().Set("Retry-After", "600")
		response.Error(w, r, 429, "RATE_LIMITED", "Tối đa 5 góp ý trong 10 phút. Vui lòng thử lại sau.")
	case errors.Is(err, domain.ErrPhoneVerificationRequired):
		response.Error(w, r, 400, "PHONE_VERIFICATION_REQUIRED", "Chưa hỗ trợ đổi số điện thoại hoặc đăng ký khảo sát qua số chưa xác minh")
	case errors.Is(err, domain.ErrInvalidInput):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Dữ liệu chưa hợp lệ")
	case errors.Is(err, domain.ErrForbidden):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "Bạn không có quyền truy cập dữ liệu này")
	case errors.Is(err, domain.ErrNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Không tìm thấy dữ liệu")
	case errors.Is(err, domain.ErrProviderDisabled):
		response.Error(w, r, http.StatusServiceUnavailable, "PAYMENT_NOT_CONFIGURED", "Kênh thanh toán chưa được cấu hình")
	case errors.Is(err, domain.ErrPaymentUnconfirmed):
		response.Error(w, r, http.StatusServiceUnavailable, "PAYMENT_UNCONFIRMED", "Payment could not be confirmed yet")
	case errors.Is(err, domain.ErrInvalidSignature):
		response.Error(w, r, http.StatusUnauthorized, "INVALID_SIGNATURE", "Invalid callback signature")
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Hệ thống chưa thể hoàn tất yêu cầu")
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}
