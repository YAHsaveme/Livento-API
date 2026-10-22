package http

import (
	"context"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGoogleBrowserCallbackRedirectsWithoutCredentials(t *testing.T) {
	uc := &fakeAuthUsecase{googleLoginFn: func(context.Context, string) (*domain.TokenResponse, error) {
		return &domain.TokenResponse{AccessToken: "private-access", RefreshToken: "private-refresh", ExpiresIn: 900}, nil
	}}
	handler := &AuthHandler{authUsecase: uc, secureCookies: true}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback?state=qa-state&code=qa-code", nil)
	req.AddCookie(&http.Cookie{Name: "oauth_state", Value: "qa-state"})
	req.AddCookie(&http.Cookie{Name: "oauth_return_to", Value: url.QueryEscape("/tham-gia?token=invitation")})
	res := httptest.NewRecorder()
	handler.GoogleCallback(res, req)
	if res.Code != 303 {
		t.Fatalf("status%d", res.Code)
	}
	target, err := url.Parse(res.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if target.Path != "/dang-nhap" || target.Query().Get("oauth") != "complete" || target.Query().Get("returnTo") != "/tham-gia?token=invitation" {
		t.Fatal("lost return destination")
	}
	for _, field := range []string{res.Header().Get("Location"), res.Body.String()} {
		if stringsContainsCredential(field) {
			t.Fatal("credentials exposed outside cookie")
		}
	}
	found := false
	for _, c := range res.Result().Cookies() {
		if c.Name == refreshCookieName {
			found = c.Value == "private-refresh" && c.HttpOnly && c.Secure
		}
	}
	if !found {
		t.Fatal("missing secure refresh cookie")
	}
}
func stringsContainsCredential(s string) bool {
	return strings.Contains(s, "private-access") || strings.Contains(s, "private-refresh")
}

func TestOAuthReturnPathRejectsExternalAndAmbiguousDestinations(t *testing.T) {
	for _, raw := range []string{"https://evil.test", "//evil.test", "/\\evil.test", "/%2f%2fevil.test", "/studio/../../evil", "/studio%0d%0aLocation:evil", "/dang-nhap", "/api/v1/auth/me"} {
		if got := safeOAuthReturnPath(raw); got != "/studio" {
			t.Errorf("unsafe destination %q became%q", raw, got)
		}
	}
	for _, raw := range []string{"/studio?workspace=one", "/tham-gia?token=invite", "/thanh-toan?plan=monthly"} {
		if got := safeOAuthReturnPath(raw); got != raw {
			t.Errorf("safe destination lost %q", raw)
		}
	}
}

func TestGoogleCallbackFailuresRedirectGenericallyAndConfiguredOrigin(t *testing.T) {
	boom := &fakeAuthUsecase{googleLoginFn: func(context.Context, string) (*domain.TokenResponse, error) {
		return nil, context.DeadlineExceeded
	}}
	for name, tc := range map[string]struct {
		url    string
		cookie string
	}{
		"missing state cookie": {"/cb?state=a&code=c", ""},
		"state mismatch":       {"/cb?state=a&code=c", "b"},
		"provider denied":      {"/cb?state=a&error=access_denied", "a"},
		"usecase failure":      {"/cb?state=a&code=c", "a"},
	} {
		h := &AuthHandler{authUsecase: boom, webBaseURL: "https://studio.example"}
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "oauth_state", Value: tc.cookie})
		}
		res := httptest.NewRecorder()
		h.GoogleCallback(res, req)
		if res.Code != 303 || res.Header().Get("Location") != "https://studio.example/dang-nhap?error=oauth_failed" {
			t.Errorf("%s: %d %q", name, res.Code, res.Header().Get("Location"))
		}
		for _, c := range res.Result().Cookies() {
			if c.Name == refreshCookieName {
				t.Errorf("%s: refresh cookie set on failure", name)
			}
		}
	}
}

func TestWebBaseURLOptionRejectsUnsafeValues(t *testing.T) {
	for raw, want := range map[string]string{"https://studio.example/": "https://studio.example", "javascript:alert(1)": "", "https://a.b/path": "", "//evil": "", "": "", "https://u:p@a.b": ""} {
		h := &AuthHandler{}
		WithWebBaseURL(raw)(h)
		if h.webBaseURL != want {
			t.Errorf("%q -> %q", raw, h.webBaseURL)
		}
	}
}
