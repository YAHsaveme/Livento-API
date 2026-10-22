package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type TikTokHandler struct {
	usecase domain.TikTokUsecase
	jwtCfg  config.JWTConfig
}

func NewTikTokHandler(usecase domain.TikTokUsecase, jwtCfg config.JWTConfig) *TikTokHandler {
	return &TikTokHandler{usecase: usecase, jwtCfg: jwtCfg}
}

func (h *TikTokHandler) RegisterRoutes(r chi.Router) {
	registerWorkspaceTikTok := func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Use(middleware.WorkspaceContext)
		r.With(middleware.RequireRole("owner", "admin")).Post("/oauth/authorize", h.BuildAuthorizationURL)
		r.With(middleware.RequireRole("owner", "admin")).Post("/oauth/token", h.ExchangeToken)
		r.Get("/readiness", h.GetReadiness)
		r.Get("/live/embed", h.GetLiveEmbed)
		r.With(middleware.RequireRole("owner", "admin")).Post("/live/embed", h.BuildLiveEmbed)
		r.With(middleware.RequireRole("owner", "admin")).Post("/live/rtmp/validate", h.ValidateRTMP)
		r.Get("/connections", h.ListConnections)
		r.Get("/connections/{connectionID}", h.GetConnection)
		r.Get("/connections/{connectionID}/profile", h.GetConnectionProfile)
		r.Get("/connections/{connectionID}/creator-info", h.QueryCreatorInfo)
		r.Get("/connections/{connectionID}/posts", h.ListPublications)
		r.Get("/connections/{connectionID}/videos", h.ListVideos)
		r.Post("/connections/{connectionID}/videos/query", h.QueryVideos)
		r.With(middleware.RequireRole("owner", "admin")).Post("/connections/{connectionID}/posts/video/direct", h.InitDirectVideoPost)
		r.With(middleware.RequireRole("owner", "admin")).Post("/connections/{connectionID}/posts/status", h.FetchPostStatus)
		r.With(middleware.RequireRole("owner", "admin")).Post("/connections/{connectionID}/refresh", h.RefreshConnection)
		r.With(middleware.RequireRole("owner", "admin")).Post("/connections/{connectionID}/revoke", h.RevokeConnection)
		r.Get("/orders/{internalOrderID}/status", h.GetOrderStatus)
	}

	r.Route("/workspaces/{tenantID}/platforms/tiktok", registerWorkspaceTikTok)
	r.Route("/tiktok/workspaces/{tenantID}", registerWorkspaceTikTok)

	r.Route("/tiktok", func(r chi.Router) {
		r.Use(middleware.Auth(h.jwtCfg))
		r.Post("/oauth/authorize", h.BuildAuthorizationURLWithTenantBody)
		r.Post("/oauth/token", h.ExchangeTokenWithTenantBody)
	})
}

func (h *TikTokHandler) BuildAuthorizationURL(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.AuthorizationURLRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.usecase.BuildAuthorizationURL(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) BuildAuthorizationURLWithTenantBody(w http.ResponseWriter, r *http.Request) {
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return
	}

	var req struct {
		TenantID string `json:"tenant_id"`
		domain.AuthorizationURLRequest
	}
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if req.TenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id is required")
		return
	}
	if !bodyTenantOperator(w, r, req.TenantID) {
		return
	}
	result, err := h.usecase.BuildAuthorizationURL(r.Context(), req.TenantID, actorID, req.AuthorizationURLRequest)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) ExchangeToken(w http.ResponseWriter, r *http.Request) {
	tenantID, actorID, ok := h.identity(w, r)
	if !ok {
		return
	}
	h.exchangeToken(w, r, tenantID, actorID)
}

func (h *TikTokHandler) ExchangeTokenWithTenantBody(w http.ResponseWriter, r *http.Request) {
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return
	}

	var req struct {
		TenantID    string `json:"tenant_id"`
		Code        string `json:"code"`
		State       string `json:"state,omitempty"`
		RedirectURI string `json:"redirect_uri,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if req.TenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant_id is required")
		return
	}
	if !bodyTenantOperator(w, r, req.TenantID) {
		return
	}
	exchangeReq := domain.ExchangeCodeRequest{Code: req.Code, State: req.State, RedirectURI: req.RedirectURI}
	result, err := h.usecase.ExchangeCode(r.Context(), req.TenantID, actorID, exchangeReq)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) GetReadiness(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	result, err := h.usecase.GetReadiness(r.Context(), tenantID, r.URL.Query().Get("connection_id"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) GetLiveEmbed(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	req := domain.TikTokLiveEmbedRequest{
		Username:    r.URL.Query().Get("username"),
		EmbedDomain: r.URL.Query().Get("embed_domain"),
	}
	result, err := h.usecase.BuildLiveEmbed(r.Context(), tenantID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) BuildLiveEmbed(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.TikTokLiveEmbedRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.usecase.BuildLiveEmbed(r.Context(), tenantID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) ValidateRTMP(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.TikTokRTMPValidationRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	result, err := h.usecase.ValidateRTMP(r.Context(), tenantID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) exchangeToken(w http.ResponseWriter, r *http.Request, tenantID, actorID string) {
	var req domain.ExchangeCodeRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	result, err := h.usecase.ExchangeCode(r.Context(), tenantID, actorID, req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, result)
}

func (h *TikTokHandler) ListConnections(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	connections, err := h.usecase.ListConnections(r.Context(), tenantID)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"connections": connections})
}

func (h *TikTokHandler) GetConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	connection, err := h.usecase.GetConnection(r.Context(), tenantID, chi.URLParam(r, "connectionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, connection)
}

func (h *TikTokHandler) GetConnectionProfile(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	profile, err := h.usecase.GetConnectionProfile(r.Context(), tenantID, chi.URLParam(r, "connectionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, profile)
}

func (h *TikTokHandler) QueryCreatorInfo(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	info, err := h.usecase.QueryCreatorInfo(r.Context(), tenantID, chi.URLParam(r, "connectionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, info)
}

func (h *TikTokHandler) InitDirectVideoPost(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.TikTokDirectVideoPostRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	req.ActorID = middleware.GetUserID(r.Context())
	result, err := h.usecase.InitDirectVideoPost(r.Context(), tenantID, chi.URLParam(r, "connectionID"), req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *TikTokHandler) FetchPostStatus(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var req domain.TikTokPostStatusRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	status, err := h.usecase.FetchPostStatus(r.Context(), tenantID, chi.URLParam(r, "connectionID"), req)
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, status)
}

func (h *TikTokHandler) RefreshConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	connection, err := h.usecase.RefreshConnection(r.Context(), tenantID, chi.URLParam(r, "connectionID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, connection)
}

func (h *TikTokHandler) RevokeConnection(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	if err := h.usecase.RevokeConnection(r.Context(), tenantID, chi.URLParam(r, "connectionID")); err != nil {
		h.handleError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *TikTokHandler) GetOrderStatus(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}

	status, err := h.usecase.GetOrderStatus(r.Context(), tenantID, chi.URLParam(r, "internalOrderID"))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, status)
}

func (h *TikTokHandler) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	signatureHeader := r.Header.Get("TikTok-Signature")
	if signatureHeader == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	if err := h.usecase.ValidateWebhook(signatureHeader, rawBody); err != nil {
		switch {
		case errors.Is(err, domain.ErrValidation):
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
		return
	}

	w.WriteHeader(http.StatusOK)

	go func() {
		if err := h.usecase.ProcessWebhook(context.Background(), rawBody); err != nil {
			slog.Default().Error("TikTok webhook processing failed", "error", err)
		}
	}()
}

func (h *TikTokHandler) identity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tenantID := chi.URLParam(r, "tenantID")
	actorID := middleware.GetUserID(r.Context())
	if actorID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return "", "", false
	}
	if tenantID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Missing tenant id")
		return "", "", false
	}
	return tenantID, actorID, true
}

// bodyTenantOperator authorizes a tenant named in a request body against the
// current database membership, not only the JWT. It writes the error response.
func bodyTenantOperator(w http.ResponseWriter, r *http.Request, tenantID string) bool {
	role, ok, err := middleware.CurrentWorkspaceRole(r, tenantID)
	if err != nil {
		response.Error(w, r, http.StatusServiceUnavailable, "WORKSPACE_CHECK_FAILED", "Chưa thể kiểm tra quyền workspace. Vui lòng thử lại.")
		return false
	}
	if !ok {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập workspace này")
		return false
	}
	if role != "owner" && role != "admin" {
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "owner or admin workspace role is required")
		return false
	}
	return true
}

func (h *TikTokHandler) ListPublications(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	page, err := h.usecase.ListPublications(r.Context(), tenant, chi.URLParam(r, "connectionID"), strings.TrimSpace(r.URL.Query().Get("cursor")))
	if err != nil {
		h.handleError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, page)
}

func (h *TikTokHandler) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrTikTokVideoListScope):
		response.Error(w, r, http.StatusForbidden, "TIKTOK_VIDEO_LIST_SCOPE_REQUIRED", "Cần cấp quyền xem video công khai cho tài khoản TikTok này.")
	case errors.Is(err, domain.ErrTikTokDisplayRateLimited):
		response.Error(w, r, http.StatusTooManyRequests, "TIKTOK_RATE_LIMITED", "TikTok đang giới hạn lượt đọc. Hãy thử lại sau.")
	case errors.Is(err, domain.ErrTikTokDisplayUnavailable):
		response.Error(w, r, http.StatusBadGateway, "TIKTOK_DISPLAY_UNAVAILABLE", "Chưa đọc được video từ TikTok. Hãy thử lại sau.")
	case errors.Is(err, domain.ErrPublicationNotFound):
		response.Error(w, r, http.StatusNotFound, "PUBLICATION_NOT_FOUND", "Không tìm thấy yêu cầu xuất bản trong tài khoản này.")
	case errors.Is(err, domain.ErrPublicationConflict):
		response.Error(w, r, http.StatusConflict, "PUBLICATION_CONFLICT", "Mã yêu cầu đã được dùng cho nội dung khác. Hãy kiểm tra lịch sử xuất bản.")
	case errors.Is(err, domain.ErrPublicationOutcomeUnknown):
		response.Error(w, r, http.StatusConflict, "PUBLICATION_OUTCOME_UNKNOWN", "Yêu cầu đang xử lý hoặc chưa xác định kết quả. Hãy kiểm tra lịch sử trước khi gửi lại.")
	case errors.Is(err, domain.ErrOAuthStateUnavailable):
		response.Error(w, r, http.StatusBadRequest, "OAUTH_STATE_UNAVAILABLE", "Yêu cầu kết nối đã hết hạn hoặc đã được sử dụng. Hãy bắt đầu lại từ Studio.")
	case errors.Is(err, domain.ErrConnectionNotFound), errors.Is(err, domain.ErrOrderNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrValidation):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, domain.ErrTokenExpired), errors.Is(err, domain.ErrPlatformAuthorizationRequired):
		response.Error(w, r, http.StatusUnauthorized, "TOKEN_EXPIRED", "Quyền kết nối TikTok đã hết hiệu lực. Hãy kết nối lại tài khoản từ Studio.")
	case errors.Is(err, domain.ErrTikTokNotConfigured):
		response.Error(w, r, http.StatusServiceUnavailable, "TIKTOK_NOT_CONFIGURED", err.Error())
	case errors.Is(err, domain.ErrCredentialEncryption):
		response.Error(w, r, http.StatusServiceUnavailable, "CREDENTIAL_ENCRYPTION_NOT_CONFIGURED", err.Error())
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Không thể hoàn tất yêu cầu TikTok. Hãy bắt đầu lại từ Studio.")
	}
}

func decodeJSON(r *http.Request, dst any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	err := decodeJSON(r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
