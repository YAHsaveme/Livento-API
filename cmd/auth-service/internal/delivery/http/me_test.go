package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
)

func meRequest(method, path, token, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestMeEndpointsRequireAValidAccessToken(t *testing.T) {
	uc := &fakeAuthUsecase{
		getMeFn: func(_ context.Context, token string) (*domain.MeResponse, error) {
			if token != "good" {
				return nil, usecase.ErrInvalidToken
			}
			return &domain.MeResponse{ID: "u1", Email: "me@example.com", FullName: "Me", HasPassword: true}, nil
		},
	}
	router := authRouter(uc)
	for name, token := range map[string]string{"no token": "", "bad token": "bad"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, meRequest(http.MethodGet, "/me", token, ""))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d", name, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, meRequest(http.MethodGet, "/me", "good", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"has_password":true`) || strings.Contains(rec.Body.String(), "password_hash") {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateMeValidatesTheName(t *testing.T) {
	var got string
	uc := &fakeAuthUsecase{updateMeFn: func(_ context.Context, _ string, req *domain.UpdateMeRequest) (*domain.MeResponse, error) {
		got = req.FullName
		return &domain.MeResponse{FullName: req.FullName}, nil
	}}
	router := authRouter(uc)
	cases := []struct {
		name, body string
		want       int
	}{
		{"ok trimmed", `{"full_name":"  Nguyễn Văn A  "}`, http.StatusOK},
		{"empty", `{"full_name":"   "}`, http.StatusBadRequest},
		{"too long", `{"full_name":"` + strings.Repeat("a", 121) + `"}`, http.StatusBadRequest},
		{"control char", `{"full_name":"a\u0007b"}`, http.StatusBadRequest},
		{"unknown field", `{"full_name":"A","is_active":false}`, http.StatusBadRequest},
		{"not json", `{`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		got = ""
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, meRequest(http.MethodPatch, "/me", "good", tc.body))
		if rec.Code != tc.want {
			t.Fatalf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
		if tc.name == "ok trimmed" && got != "Nguyễn Văn A" {
			t.Fatalf("name was not trimmed: %q", got)
		}
		if tc.want != http.StatusOK && got != "" {
			t.Fatalf("%s: the usecase must not be called", tc.name)
		}
	}
}

func TestChangePasswordHTTPMapsErrorsAndIssuesAFreshSession(t *testing.T) {
	var err error
	uc := &fakeAuthUsecase{changePasswordFn: func(context.Context, string, *domain.ChangePasswordRequest) (*domain.TokenResponse, error) {
		if err != nil {
			return nil, err
		}
		return &domain.TokenResponse{AccessToken: "a2", RefreshToken: "r2", ExpiresIn: 900}, nil
	}}
	good := `{"current_password":"Old-password-123","new_password":"New-password-456"}`
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		authRouter(uc).ServeHTTP(rec, meRequest(http.MethodPost, "/me/password", "good", body)) // fresh router: the IP limiter is per router
		return rec
	}

	if rec := post(`{"current_password":"","new_password":"New-password-456"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing current password: %d", rec.Code)
	}
	if rec := post(`{"current_password":"x","new_password":"weak"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("weak new password: %d", rec.Code)
	}
	if rec := post(good); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r2") {
		t.Fatalf("success: %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		err  error
		want int
	}{
		{usecase.ErrWrongPassword, http.StatusUnauthorized},
		{usecase.ErrInvalidToken, http.StatusUnauthorized},
		{usecase.ErrPasswordUnchanged, http.StatusBadRequest},
		{errors.New("redis down"), http.StatusInternalServerError},
	} {
		err = tc.err
		if rec := post(good); rec.Code != tc.want {
			t.Fatalf("%v: %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

func TestChangePasswordIsRateLimited(t *testing.T) {
	router := authRouter(&fakeAuthUsecase{changePasswordFn: func(context.Context, string, *domain.ChangePasswordRequest) (*domain.TokenResponse, error) {
		return nil, usecase.ErrWrongPassword
	}})
	body := `{"current_password":"x","new_password":"New-password-456"}`
	var last int
	for i := 0; i < 7; i++ {
		rec := httptest.NewRecorder()
		req := meRequest(http.MethodPost, "/me/password", "good", body)
		req.RemoteAddr = "203.0.113.9:4000"
		router.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("the 7th guess in a minute must be limited, got %d", last)
	}
}
