package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func TestWriteTokenResponseUsesSecureHTTPOnlyCookieForWeb(t *testing.T) {
	handler := &AuthHandler{secureCookies: true, refreshCookieTTL: 14 * 24 * time.Hour}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	request.Header.Set(webClientHeader, webClientValue)

	handler.writeTokenResponse(recorder, request, &domain.TokenResponse{
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
		ExpiresIn:    900,
	}, true, false)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}

	var body struct {
		Data domain.TokenResponse `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Data.AccessToken != "access-token" || body.Data.RefreshToken != "" {
		t.Fatalf("unexpected token response: %#v", body)
	}

	var refreshCookie *http.Cookie
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == refreshCookieName {
			refreshCookie = cookie
			break
		}
	}
	if refreshCookie == nil {
		t.Fatal("refresh cookie was not set")
	}
	if !refreshCookie.HttpOnly || !refreshCookie.Secure {
		t.Fatalf("refresh cookie security flags = HttpOnly:%v Secure:%v", refreshCookie.HttpOnly, refreshCookie.Secure)
	}
	if refreshCookie.Path != authCookiePath || refreshCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("refresh cookie scope = Path:%q SameSite:%v", refreshCookie.Path, refreshCookie.SameSite)
	}
	if refreshCookie.Value != "refresh-token" || refreshCookie.MaxAge <= 0 {
		t.Fatalf("unexpected refresh cookie: %#v", refreshCookie)
	}
}

func TestRefreshCookieRequiresWebClientHeader(t *testing.T) {
	handler := &AuthHandler{}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{}`))
	request.AddCookie(&http.Cookie{Name: refreshCookieName, Value: "refresh-token"})

	_, fromCookie, err := handler.refreshTokenFromRequest(request)
	if err != errWebClientHeaderRequired || !fromCookie {
		t.Fatalf("fromCookie = %v, err = %v", fromCookie, err)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{}`))
	request.Header.Set(webClientHeader, webClientValue)
	request.AddCookie(&http.Cookie{Name: refreshCookieName, Value: "refresh-token"})

	token, fromCookie, err := handler.refreshTokenFromRequest(request)
	if err != nil || !fromCookie || token != "refresh-token" {
		t.Fatalf("token = %q, fromCookie = %v, err = %v", token, fromCookie, err)
	}
}
