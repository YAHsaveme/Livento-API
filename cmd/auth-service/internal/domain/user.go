package domain

import (
	"context"
	"time"
)

// User represents a registered user in the system.
type User struct {
	EmailVerifiedAt *time.Time `json:"email_verified_at,omitempty"`
	LegalVersion    string     `json:"legal_version"`
	ID              string     `json:"id"`
	Email           string     `json:"email"`
	PasswordHash    string     `json:"-"`
	GoogleID        *string    `json:"google_id,omitempty"`
	FullName        string     `json:"full_name,omitempty"`
	IsActive        bool       `json:"is_active"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// RegisterRequest is the payload for user registration.
type RegisterRequest struct {
	LegalVersion string `json:"legal_version"`
	Email        string `json:"email"`
	Password     string `json:"password"`
	FullName     string `json:"full_name,omitempty"`
	// WorkspaceName is the first workspace name typed at sign-up (kept briefly so verification can finish in another browser).
	WorkspaceName string `json:"workspace_name,omitempty"`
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
	UpdateFullName(ctx context.Context, id string, fullName string) error
	// UpdatePasswordIf is a compare-and-set: it writes only while the stored hash still equals oldHash, so a change
	// verified against an old read can never overwrite a reset that completed meanwhile. false = not applied.
	UpdatePasswordIf(ctx context.Context, id string, oldHash, newHash string) (bool, error)
}

// TokenRepository defines the data access contract for tokens.
type TokenRepository interface {
	StoreRefreshToken(ctx context.Context, tokenID string, userID string, expiresAt time.Time) error
	RevokeRefreshToken(ctx context.Context, tokenID string) error
	IsRefreshTokenRevoked(ctx context.Context, tokenID string) (bool, error)

	// StoreOTP replaces any pending OTP hash and resets its wrong-guess counter.
	StoreOTP(ctx context.Context, email string, otp string, expiresAt time.Time) error
	// ConsumeOTP atomically compares the stored hash and deletes it on a match. A mismatch counts as a wrong
	// guess; after maxAttempts the OTP is deleted too. It never distinguishes "none" from "wrong" to the caller.
	ConsumeOTP(ctx context.Context, email string, otpHash string, maxAttempts int) (bool, error)

	// SetTokensValidAfter makes every refresh token issued before `after` unusable (all sessions of the user).
	SetTokensValidAfter(ctx context.Context, userID string, after time.Time, ttl time.Duration) error
	TokensValidAfter(ctx context.Context, userID string) (time.Time, error)

	// StorePendingWorkspaceName keeps the sign-up workspace name for ttl (best effort; no schema).
	StorePendingWorkspaceName(ctx context.Context, userID, name string, ttl time.Duration) error
	// PendingWorkspaceName returns it, or "" when none/expired.
	PendingWorkspaceName(ctx context.Context, userID string) (string, error)
}

// MeResponse is the signed-in user's own account.
type MeResponse struct {
	EmailVerified        bool      `json:"email_verified"`
	LegalVersion         string    `json:"legal_version"`
	RequiredLegalVersion string    `json:"required_legal_version"`
	ID                   string    `json:"id"`
	Email                string    `json:"email"`
	FullName             string    `json:"full_name"`
	PendingWorkspaceName string    `json:"pending_workspace_name,omitempty"`
	HasPassword          bool      `json:"has_password"`
	CreatedAt            time.Time `json:"created_at"`
}

// ChangePasswordRequest is the payload of POST /me/password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// UpdateMeRequest is the payload of PATCH /me.
type UpdateMeRequest struct {
	FullName string `json:"full_name"`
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
	// Me* methods act on the user proven by a valid ACCESS token.
	GetMe(ctx context.Context, accessToken string) (*MeResponse, error)
	UpdateMe(ctx context.Context, accessToken string, req *UpdateMeRequest) (*MeResponse, error)
	ChangePassword(ctx context.Context, accessToken string, req *ChangePasswordRequest) (*TokenResponse, error)
}
