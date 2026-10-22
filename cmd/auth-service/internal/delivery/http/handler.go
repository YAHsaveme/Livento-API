package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// AuthHandler exposes HTTP endpoints for authentication.
type AuthHandler struct {
	authUsecase      domain.AuthUsecase
	oauthCfg         *oauth2.Config
	secureCookies    bool
	webBaseURL       string
	refreshCookieTTL time.Duration
}

// NewAuthHandler registers auth routes on the provided chi.Router.
func NewAuthHandler(r chi.Router, authUsecase domain.AuthUsecase, oauthCfg *oauth2.Config, options ...HandlerOption) {
	handler := &AuthHandler{
		authUsecase:      authUsecase,
		oauthCfg:         oauthCfg,
		refreshCookieTTL: 7 * 24 * time.Hour,
	}
	for _, option := range options {
		option(handler)
	}

	registerVerificationRoutes(r, handler)
	// Login and register routes need strict rate limiting (e.g. 10 req/min/IP)
	r.With(httprate.LimitByIP(10, 1*time.Minute)).Post("/register", handler.Register)
	r.With(httprate.LimitByIP(10, 1*time.Minute)).Post("/login", handler.Login)
	r.With(httprate.LimitByIP(60, 1*time.Minute)).Post("/refresh", handler.Refresh)
	r.Post("/revoke", handler.Revoke)
	r.Post("/logout", handler.Logout)

	// The signed-in user's own account (Bearer access token). Password change is the guessable one: tight limit.
	r.With(httprate.LimitByIP(30, 1*time.Minute)).Get("/me", handler.GetMe)
	r.With(httprate.LimitByIP(30, 1*time.Minute)).Patch("/me", handler.UpdateMe)
	r.With(httprate.LimitByIP(5, 1*time.Minute)).Post("/me/password", handler.ChangePassword)

	// Google OAuth2 endpoints
	r.With(httprate.LimitByIP(10, 1*time.Minute)).Get("/google/login", handler.GoogleLogin)
	r.Get("/google/callback", handler.GoogleCallback)

	// Password reset routes (Rate limit 3 requests/minute/IP)
	r.With(httprate.LimitByIP(3, 1*time.Minute)).Post("/forgot-password", handler.ForgotPassword)
	r.With(httprate.LimitByIP(3, 1*time.Minute)).Post("/reset-password", handler.ResetPassword)
}

// Register handles POST /register
func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req domain.RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	email, err := normalizeEmail(req.Email)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Email is invalid")
		return
	}
	if err := validatePassword(req.Password); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	req.Email = email
	req.FullName = strings.TrimSpace(req.FullName)

	user, err := h.authUsecase.Register(r.Context(), &req)
	if err != nil {
		if errors.Is(err, usecase.ErrLegalConsent) {
			response.Error(w, r, 400, "LEGAL_CONSENT_REQUIRED", "Vui lòng đồng ý điều khoản hiện hành.")
			return
		}
		if errors.Is(err, usecase.ErrEmailAlreadyExists) {
			response.Error(w, r, http.StatusConflict, "CONFLICT", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to register user")
		return
	}

	response.JSON(w, r, http.StatusCreated, user)
}

// Login handles POST /login
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req domain.AuthRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	email, err := normalizeEmail(req.Email)
	if err != nil || req.Password == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Email and password are required")
		return
	}
	req.Email = email

	tokens, err := h.authUsecase.Login(r.Context(), &req)
	if err != nil {
		if errors.Is(err, usecase.ErrLoginThrottled) {
			w.Header().Set("Retry-After", "900")
			response.Error(w, r, http.StatusTooManyRequests, "LOGIN_THROTTLED", "Quá nhiều lần đăng nhập sai. Vui lòng thử lại sau 15 phút.")
			return
		}
		if errors.Is(err, usecase.ErrInvalidCredentials) {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", err.Error())
			return
		}
		if errors.Is(err, usecase.ErrAccountDisabled) {
			response.Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Login failed")
		return
	}

	h.writeTokenResponse(w, r, tokens, req.Remember, false)
}

// Refresh handles POST /refresh
func (h *AuthHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	refreshToken, fromCookie, err := h.refreshTokenFromRequest(r)
	if err != nil {
		if errors.Is(err, errWebClientHeaderRequired) {
			response.Error(w, r, http.StatusForbidden, "CSRF_REJECTED", err.Error())
			return
		}
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	if refreshToken == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Refresh token is required")
		return
	}

	tokens, err := h.authUsecase.Refresh(r.Context(), refreshToken)
	if err != nil {
		if errors.Is(err, usecase.ErrInvalidToken) || errors.Is(err, usecase.ErrTokenRevoked) {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Token refresh failed")
		return
	}

	h.writeTokenResponse(w, r, tokens, h.rememberFromRequest(r), fromCookie)
}

// Revoke handles POST /revoke
func (h *AuthHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	refreshToken, fromCookie, err := h.refreshTokenFromRequest(r)
	if err != nil {
		if errors.Is(err, errWebClientHeaderRequired) {
			response.Error(w, r, http.StatusForbidden, "CSRF_REJECTED", err.Error())
			return
		}
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	if refreshToken == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Refresh token is required")
		return
	}

	if err := h.authUsecase.Revoke(r.Context(), refreshToken); err != nil {
		if errors.Is(err, usecase.ErrInvalidToken) {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Token revocation failed")
		return
	}
	if fromCookie {
		h.clearAuthCookies(w)
	}

	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Token revoked successfully"})
}

// Logout revokes a refresh token when possible and always clears browser cookies.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	refreshToken, _, err := h.refreshTokenFromRequest(r)
	if err != nil && !errors.Is(err, errWebClientHeaderRequired) {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	if refreshToken != "" {
		_ = h.authUsecase.Revoke(r.Context(), refreshToken)
	}
	h.clearAuthCookies(w)
	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Logged out successfully"})
}

// GoogleLogin handles GET /google/login
func (h *AuthHandler) GoogleLogin(w http.ResponseWriter, r *http.Request) {
	if h.oauthCfg == nil {
		h.redirectWeb(w, r, "/dang-nhap?error=oauth_failed")
		return
	}

	state := uuid.New().String()
	http.SetCookie(w, &http.Cookie{Name: "oauth_return_to", Value: url.QueryEscape(safeOAuthReturnPath(r.URL.Query().Get("returnTo"))), Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: 300})
	http.SetCookie(w, &http.Cookie{
		Name:     "oauth_state",
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   300,
	})

	url := h.oauthCfg.AuthCodeURL(state, oauth2.AccessTypeOffline)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// GoogleCallback handles GET /google/callback. It is a browser navigation, so every outcome is a
// 303 redirect to the Studio site (never JSON, never credentials in the URL):
//
//	success -> {web}/dang-nhap?oauth=complete&returnTo=<safe internal path>  (refresh cookie set)
//	failure -> {web}/dang-nhap?error=oauth_failed                             (generic code)
func (h *AuthHandler) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	clear := func(name string) {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	fail := func() {
		clear("oauth_state")
		clear("oauth_return_to")
		h.redirectWeb(w, r, "/dang-nhap?error=oauth_failed")
	}
	cookie, err := r.Cookie("oauth_state")
	if err != nil || cookie.Value == "" || r.URL.Query().Get("state") != cookie.Value {
		fail()
		return
	}
	clear("oauth_state")

	code := r.URL.Query().Get("code")
	if code == "" {
		fail()
		return
	}

	tokens, err := h.authUsecase.GoogleLogin(r.Context(), code)
	if err != nil {
		fail()
		return
	}

	destination := "/studio"
	if saved, e := r.Cookie("oauth_return_to"); e == nil {
		if decoded, e := url.QueryUnescape(saved.Value); e == nil {
			destination = safeOAuthReturnPath(decoded)
		}
	}
	clear("oauth_return_to")
	h.setAuthCookies(w, tokens.RefreshToken, true)
	// Browser obtains its short-lived access token through the cookie refresh endpoint.
	// Never put access or refresh credentials in a browser redirect URL.
	h.redirectWeb(w, r, "/dang-nhap?oauth=complete&returnTo="+url.QueryEscape(destination))
}

// redirectWeb sends the browser to a fixed internal Studio path, on webBaseURL when configured.
func (h *AuthHandler) redirectWeb(w http.ResponseWriter, r *http.Request, target string) {
	http.Redirect(w, r, h.webBaseURL+target, http.StatusSeeOther)
}

// ForgotPassword handles POST /forgot-password
func (h *AuthHandler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	var req domain.ForgotPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	email, err := normalizeEmail(req.Email)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Email is invalid")
		return
	}
	req.Email = email

	if err := h.authUsecase.ForgotPassword(r.Context(), &req); err != nil {
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to process request")
		return
	}

	// Always return 200 OK to prevent email enumeration
	response.JSON(w, r, http.StatusOK, map[string]string{"message": "If the email exists, an OTP has been sent."})
}

// ResetPassword handles POST /reset-password
func (h *AuthHandler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	var req domain.ResetPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}

	email, err := normalizeEmail(req.Email)
	if err != nil || req.OTP == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Email, OTP, and new_password are required")
		return
	}
	if err := validatePassword(req.NewPassword); err != nil {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
		return
	}
	req.Email = email

	if err := h.authUsecase.ResetPassword(r.Context(), &req); err != nil {
		if errors.Is(err, usecase.ErrInvalidOTP) {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", err.Error())
			return
		}
		if errors.Is(err, usecase.ErrUserNotFound) {
			response.Error(w, r, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to reset password")
		return
	}

	response.JSON(w, r, http.StatusOK, map[string]string{"message": "Password has been reset successfully"})
}
