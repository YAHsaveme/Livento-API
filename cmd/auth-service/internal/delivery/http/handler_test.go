package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
)

type fakeAuthUsecase struct {
	registerFn       func(context.Context, *domain.RegisterRequest) (*domain.User, error)
	loginFn          func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error)
	googleLoginFn    func(context.Context, string) (*domain.TokenResponse, error)
	refreshFn        func(context.Context, string) (*domain.TokenResponse, error)
	revokeFn         func(context.Context, string) error
	forgotPasswordFn func(context.Context, *domain.ForgotPasswordRequest) error
	resetPasswordFn  func(context.Context, *domain.ResetPasswordRequest) error
	getMeFn          func(context.Context, string) (*domain.MeResponse, error)
	updateMeFn       func(context.Context, string, *domain.UpdateMeRequest) (*domain.MeResponse, error)
	changePasswordFn func(context.Context, string, *domain.ChangePasswordRequest) (*domain.TokenResponse, error)
}

func (f *fakeAuthUsecase) Register(ctx context.Context, req *domain.RegisterRequest) (*domain.User, error) {
	return f.registerFn(ctx, req)
}

func (f *fakeAuthUsecase) Login(ctx context.Context, req *domain.AuthRequest) (*domain.TokenResponse, error) {
	return f.loginFn(ctx, req)
}

func (f *fakeAuthUsecase) GoogleLogin(ctx context.Context, code string) (*domain.TokenResponse, error) {
	return f.googleLoginFn(ctx, code)
}

func (f *fakeAuthUsecase) Refresh(ctx context.Context, refreshToken string) (*domain.TokenResponse, error) {
	return f.refreshFn(ctx, refreshToken)
}

func (f *fakeAuthUsecase) Revoke(ctx context.Context, refreshToken string) error {
	return f.revokeFn(ctx, refreshToken)
}

func (f *fakeAuthUsecase) ForgotPassword(ctx context.Context, req *domain.ForgotPasswordRequest) error {
	return f.forgotPasswordFn(ctx, req)
}

func (f *fakeAuthUsecase) ResetPassword(ctx context.Context, req *domain.ResetPasswordRequest) error {
	return f.resetPasswordFn(ctx, req)
}

func (f *fakeAuthUsecase) GetMe(ctx context.Context, token string) (*domain.MeResponse, error) {
	return f.getMeFn(ctx, token)
}

func (f *fakeAuthUsecase) UpdateMe(ctx context.Context, token string, req *domain.UpdateMeRequest) (*domain.MeResponse, error) {
	return f.updateMeFn(ctx, token, req)
}

func (f *fakeAuthUsecase) ChangePassword(ctx context.Context, token string, req *domain.ChangePasswordRequest) (*domain.TokenResponse, error) {
	return f.changePasswordFn(ctx, token, req)
}

func TestRegisterHTTP(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		registerFn func(context.Context, *domain.RegisterRequest) (*domain.User, error)
		wantStatus int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing fields", body: `{"email":"user@example.com"}`, wantStatus: http.StatusBadRequest},
		{
			name: "duplicate email",
			body: `{"email":"user@example.com","password":"StrongPass123!"}`,
			registerFn: func(context.Context, *domain.RegisterRequest) (*domain.User, error) {
				return nil, usecase.ErrEmailAlreadyExists
			},
			wantStatus: http.StatusConflict,
		},
		{
			name: "unexpected error",
			body: `{"email":"user@example.com","password":"StrongPass123!"}`,
			registerFn: func(context.Context, *domain.RegisterRequest) (*domain.User, error) {
				return nil, errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"email":"user@example.com","password":"StrongPass123!","full_name":"Test User"}`,
			registerFn: func(_ context.Context, req *domain.RegisterRequest) (*domain.User, error) {
				if req.Email != "user@example.com" || req.FullName != "Test User" {
					t.Fatalf("request = %#v", req)
				}
				return &domain.User{ID: "user-1", Email: req.Email, FullName: req.FullName, IsActive: true}, nil
			},
			wantStatus: http.StatusCreated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{registerFn: tt.registerFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestLoginHTTP(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		loginFn    func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error)
		wantStatus int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing fields", body: `{"email":"user@example.com"}`, wantStatus: http.StatusBadRequest},
		{
			name: "invalid credentials",
			body: `{"email":"user@example.com","password":"wrong"}`,
			loginFn: func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error) {
				return nil, usecase.ErrInvalidCredentials
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "disabled account",
			body: `{"email":"user@example.com","password":"secret"}`,
			loginFn: func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error) {
				return nil, usecase.ErrAccountDisabled
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "unexpected error",
			body: `{"email":"user@example.com","password":"secret"}`,
			loginFn: func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error) {
				return nil, errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"email":"user@example.com","password":"secret"}`,
			loginFn: func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error) {
				return &domain.TokenResponse{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 900}, nil
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{loginFn: tt.loginFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestRefreshHTTP(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		refreshFn  func(context.Context, string) (*domain.TokenResponse, error)
		wantStatus int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing token", body: `{}`, wantStatus: http.StatusBadRequest},
		{
			name: "invalid token",
			body: `{"refresh_token":"bad"}`,
			refreshFn: func(context.Context, string) (*domain.TokenResponse, error) {
				return nil, usecase.ErrInvalidToken
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "revoked token",
			body: `{"refresh_token":"revoked"}`,
			refreshFn: func(context.Context, string) (*domain.TokenResponse, error) {
				return nil, usecase.ErrTokenRevoked
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "unexpected error",
			body: `{"refresh_token":"refresh"}`,
			refreshFn: func(context.Context, string) (*domain.TokenResponse, error) {
				return nil, errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"refresh_token":"refresh"}`,
			refreshFn: func(_ context.Context, refreshToken string) (*domain.TokenResponse, error) {
				if refreshToken != "refresh" {
					t.Fatalf("refreshToken = %q", refreshToken)
				}
				return &domain.TokenResponse{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 900}, nil
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{refreshFn: tt.refreshFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/refresh", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestRevokeHTTP(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		revokeFn   func(context.Context, string) error
		wantStatus int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing token", body: `{}`, wantStatus: http.StatusBadRequest},
		{
			name: "invalid token",
			body: `{"refresh_token":"bad"}`,
			revokeFn: func(context.Context, string) error {
				return usecase.ErrInvalidToken
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "unexpected error",
			body: `{"refresh_token":"refresh"}`,
			revokeFn: func(context.Context, string) error {
				return errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"refresh_token":"refresh"}`,
			revokeFn: func(_ context.Context, refreshToken string) error {
				if refreshToken != "refresh" {
					t.Fatalf("refreshToken = %q", refreshToken)
				}
				return nil
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{revokeFn: tt.revokeFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestLogoutHTTPRevokesRefreshToken(t *testing.T) {
	router := authRouter(&fakeAuthUsecase{
		revokeFn: func(_ context.Context, refreshToken string) error {
			if refreshToken != "refresh" {
				t.Fatalf("refreshToken = %q", refreshToken)
			}
			return nil
		},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(`{"refresh_token":"refresh"}`))

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
}

func TestForgotPasswordHTTP(t *testing.T) {
	tests := []struct {
		name             string
		body             string
		forgotPasswordFn func(context.Context, *domain.ForgotPasswordRequest) error
		wantStatus       int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing email", body: `{}`, wantStatus: http.StatusBadRequest},
		{
			name: "unexpected error",
			body: `{"email":"user@example.com"}`,
			forgotPasswordFn: func(context.Context, *domain.ForgotPasswordRequest) error {
				return errors.New("mail unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"email":"user@example.com"}`,
			forgotPasswordFn: func(_ context.Context, req *domain.ForgotPasswordRequest) error {
				if req.Email != "user@example.com" {
					t.Fatalf("request = %#v", req)
				}
				return nil
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{forgotPasswordFn: tt.forgotPasswordFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/forgot-password", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestResetPasswordHTTP(t *testing.T) {
	tests := []struct {
		name            string
		body            string
		resetPasswordFn func(context.Context, *domain.ResetPasswordRequest) error
		wantStatus      int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing fields", body: `{"email":"user@example.com","otp":"123456"}`, wantStatus: http.StatusBadRequest},
		{
			name: "invalid otp",
			body: `{"email":"user@example.com","otp":"000000","new_password":"NewStrongPass123!"}`,
			resetPasswordFn: func(context.Context, *domain.ResetPasswordRequest) error {
				return usecase.ErrInvalidOTP
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "success",
			body: `{"email":"user@example.com","otp":"123456","new_password":"NewStrongPass123!"}`,
			resetPasswordFn: func(_ context.Context, req *domain.ResetPasswordRequest) error {
				if req.Email != "user@example.com" || req.OTP != "123456" || req.NewPassword != "NewStrongPass123!" {
					t.Fatalf("request = %#v", req)
				}
				return nil
			},
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := authRouter(&fakeAuthUsecase{resetPasswordFn: tt.resetPasswordFn})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/reset-password", strings.NewReader(tt.body))

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func authRouter(uc *fakeAuthUsecase) *chi.Mux {
	if uc.registerFn == nil {
		uc.registerFn = func(context.Context, *domain.RegisterRequest) (*domain.User, error) {
			return &domain.User{ID: "user-1", Email: "user@example.com"}, nil
		}
	}
	if uc.loginFn == nil {
		uc.loginFn = func(context.Context, *domain.AuthRequest) (*domain.TokenResponse, error) {
			return &domain.TokenResponse{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 900}, nil
		}
	}
	if uc.googleLoginFn == nil {
		uc.googleLoginFn = func(context.Context, string) (*domain.TokenResponse, error) {
			return &domain.TokenResponse{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 900}, nil
		}
	}
	if uc.refreshFn == nil {
		uc.refreshFn = func(context.Context, string) (*domain.TokenResponse, error) {
			return &domain.TokenResponse{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 900}, nil
		}
	}
	if uc.revokeFn == nil {
		uc.revokeFn = func(context.Context, string) error {
			return nil
		}
	}
	if uc.forgotPasswordFn == nil {
		uc.forgotPasswordFn = func(context.Context, *domain.ForgotPasswordRequest) error {
			return nil
		}
	}
	if uc.resetPasswordFn == nil {
		uc.resetPasswordFn = func(context.Context, *domain.ResetPasswordRequest) error {
			return nil
		}
	}

	router := chi.NewRouter()
	NewAuthHandler(router, uc, nil)
	return router
}
