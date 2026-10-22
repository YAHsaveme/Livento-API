package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/pkg/response"
)

const (
	refreshCookieName  = "livento_refresh"
	rememberCookieName = "livento_remember"
	webClientHeader    = "X-Livento-Client"
	webClientValue     = "web"
	authCookiePath     = "/api/v1/auth"
)

var errWebClientHeaderRequired = errors.New("web client header is required for cookie authentication")

type HandlerOption func(*AuthHandler)

func WithSecureCookies(enabled bool) HandlerOption {
	return func(handler *AuthHandler) {
		handler.secureCookies = enabled
	}
}

// WithWebBaseURL sets the Studio origin (scheme://host[:port], no path) used for browser redirects after
// Google OAuth. Empty or invalid keeps same-origin relative redirects (API served behind the Studio host).
func WithWebBaseURL(raw string) HandlerOption {
	return func(handler *AuthHandler) {
		u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
		if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.Path == "" && u.RawQuery == "" && u.User == nil {
			handler.webBaseURL = u.Scheme + "://" + u.Host
		}
	}
}

func WithRefreshCookieTTL(ttl time.Duration) HandlerOption {
	return func(handler *AuthHandler) {
		if ttl > 0 {
			handler.refreshCookieTTL = ttl
		}
	}
}

func (h *AuthHandler) refreshTokenFromRequest(r *http.Request) (string, bool, error) {
	var payload struct {
		RefreshToken string `json:"refresh_token"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil && !errors.Is(err, io.EOF) {
			return "", false, err
		}
	}
	if token := strings.TrimSpace(payload.RefreshToken); token != "" {
		return token, false, nil
	}

	cookie, err := r.Cookie(refreshCookieName)
	if err != nil {
		return "", false, nil
	}
	if r.Header.Get(webClientHeader) != webClientValue {
		return "", true, errWebClientHeaderRequired
	}
	return strings.TrimSpace(cookie.Value), true, nil
}

func (h *AuthHandler) writeTokenResponse(w http.ResponseWriter, r *http.Request, tokens *domain.TokenResponse, remember, forceWeb bool) {
	isWeb := forceWeb || r.Header.Get(webClientHeader) == webClientValue
	if !isWeb {
		response.JSON(w, r, http.StatusOK, tokens)
		return
	}

	h.setAuthCookies(w, tokens.RefreshToken, remember)
	webTokens := *tokens
	webTokens.RefreshToken = ""
	response.JSON(w, r, http.StatusOK, &webTokens)
}

func (h *AuthHandler) setAuthCookies(w http.ResponseWriter, refreshToken string, remember bool) {
	maxAge := 0
	if remember {
		maxAge = int(h.refreshCookieTTL.Seconds())
	}

	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    refreshToken,
		Path:     authCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     rememberCookieName,
		Value:    map[bool]string{true: "1", false: "0"}[remember],
		Path:     authCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.secureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *AuthHandler) rememberFromRequest(r *http.Request) bool {
	cookie, err := r.Cookie(rememberCookieName)
	return err == nil && cookie.Value == "1"
}

func (h *AuthHandler) clearAuthCookies(w http.ResponseWriter) {
	for _, name := range []string{refreshCookieName, rememberCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     authCookiePath,
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   h.secureCookies,
			SameSite: http.SameSiteLaxMode,
		})
	}
}
