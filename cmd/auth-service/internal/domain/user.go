package domain

import (
	"context"
	"time"
)

// User represents a registered user in the system.
type User struct {
	ID           string    `json:"id"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	GoogleID     *string   `json:"google_id,omitempty"`
	FullName     string    `json:"full_name,omitempty"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RegisterRequest is the payload for user registration.
type RegisterRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	FullName string `json:"full_name,omitempty"`
}

// OAuthGoogleRequest is the payload for Google OAuth callback.
type OAuthGoogleRequest struct {
	Code string `json:"code"`
}

// ForgotPasswordRequest is the payload for requesting an OTP.
type ForgotPasswordRequest struct {
	Email string `json:"email"`
}

// ResetPasswordRequest is the payload for resetting the password.
type ResetPasswordRequest struct {
	Email       string `json:"email"`
	OTP         string `json:"otp"`
	NewPassword string `json:"new_password"`
}

// AuthRequest is the payload for user login.
type AuthRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Remember bool   `json:"remember,omitempty"`
}

// RefreshRequest is the payload for token refresh.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// RevokeRequest is the payload for token revocation.
type RevokeRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// TokenResponse is the response containing access and refresh tokens.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"` // seconds until access token expires
}

// WorkspaceAccess is the authorization scope embedded in short-lived access tokens.
type WorkspaceAccess struct {
	TenantID string
	Role     string
}

// UserRepository defines the data access contract for users.
type UserRepository interface {
	CreateUser(ctx context.Context, user *User) error
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	GetUserByGoogleID(ctx context.Context, googleID string) (*User, error)
	GetUserByID(ctx context.Context, id string) (*User, error)
	ListWorkspaceAccess(ctx context.Context, userID string) ([]WorkspaceAccess, error)
	UpdatePassword(ctx context.Context, id string, newPasswordHash string) error
}

// TokenRepository defines the data access contract for tokens.
type TokenRepository interface {
	StoreRefreshToken(ctx context.Context, tokenID string, userID string, expiresAt time.Time) error
	RevokeRefreshToken(ctx context.Context, tokenID string) error
	IsRefreshTokenRevoked(ctx context.Context, tokenID string) (bool, error)

	StoreOTP(ctx context.Context, email string, otp string, expiresAt time.Time) error
	GetOTP(ctx context.Context, email string) (string, error)
	DeleteOTP(ctx context.Context, email string) error
}

// AuthUsecase defines the business logic contract for auth.
type AuthUsecase interface {
	Register(ctx context.Context, req *RegisterRequest) (*User, error)
	Login(ctx context.Context, req *AuthRequest) (*TokenResponse, error)
	GoogleLogin(ctx context.Context, code string) (*TokenResponse, error)
	Refresh(ctx context.Context, refreshToken string) (*TokenResponse, error)
	Revoke(ctx context.Context, refreshToken string) error
	ForgotPassword(ctx context.Context, req *ForgotPasswordRequest) error
	ResetPassword(ctx context.Context, req *ResetPasswordRequest) error
}
