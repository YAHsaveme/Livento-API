package usecase

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/mailer"
)

// pendingWorkspaceNameTTL: how long the sign-up workspace name is remembered for verification in another browser.
const pendingWorkspaceNameTTL = 30 * 24 * time.Hour

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrEmailAlreadyExists = errors.New("email already registered")
	ErrAccountDisabled    = errors.New("account is disabled")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrTokenRevoked       = errors.New("token has been revoked")
	ErrSigningKeyMissing  = errors.New("jwt signing key is not configured")
	ErrInvalidOTP         = errors.New("invalid or expired OTP")
	ErrUserNotFound       = errors.New("user not found")
	ErrWrongPassword      = errors.New("current password is incorrect")
	ErrPasswordUnchanged  = errors.New("new password must differ from the current one")
)

// maxOTPAttempts wrong guesses delete the OTP (the user must request a new one).
const maxOTPAttempts = 5

type authUsecase struct {
	security  AccountSecurity
	attempts  LoginAttempts
	userRepo  domain.UserRepository
	tokenRepo domain.TokenRepository
	cfg       config.JWTConfig
	oauthCfg  *oauth2.Config
	mailer    mailer.Mailer
	// async runs the mail send off the request path so the public forgot-password answer takes the same time
	// whether or not the account exists (tests replace it with a synchronous call).
	async func(func())
}

// NewAuthUsecase creates a new auth business logic layer.
func NewAuthUsecase(userRepo domain.UserRepository, tokenRepo domain.TokenRepository, cfg config.JWTConfig, oauthCfg *oauth2.Config, mailer mailer.Mailer) domain.AuthUsecase {
	security, _ := userRepo.(AccountSecurity)
	attempts, _ := tokenRepo.(LoginAttempts)
	return &authUsecase{
		security: security, attempts: attempts,
		userRepo:  userRepo,
		tokenRepo: tokenRepo,
		cfg:       cfg,
		oauthCfg:  oauthCfg,
		mailer:    mailer,
		async:     func(f func()) { go f() },
	}
}

func (u *authUsecase) Register(ctx context.Context, req *domain.RegisterRequest) (*domain.User, error) {
	if u.security != nil && req.LegalVersion != CurrentLegalVersion {
		return nil, ErrLegalConsent
	}
	// Optional early check, but DB unique constraint is the real safeguard
	existing, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrEmailAlreadyExists
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	user := &domain.User{
		Email:        req.Email,
		LegalVersion: req.LegalVersion,
		PasswordHash: string(hashed),
		FullName:     req.FullName,
	}

	if err := u.userRepo.CreateUser(ctx, user); err != nil {
		if strings.Contains(err.Error(), "duplicate key value") || strings.Contains(err.Error(), "23505") {
			return nil, ErrEmailAlreadyExists
		}
		return nil, err
	}

	// Best effort: a lost name only means the first-run screen asks again. Over-long input is not a real name.
	if name := strings.TrimSpace(req.WorkspaceName); name != "" && utf8.RuneCountInString(name) <= 120 {
		if err := u.tokenRepo.StorePendingWorkspaceName(ctx, user.ID, name, pendingWorkspaceNameTTL); err != nil {
			slog.Warn("store pending workspace name failed", "error", err)
		}
	}

	u.async(func() {
		if u.security != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := u.requestVerificationFor(ctx, user); err != nil {
				slog.Error("verification mail request failed", "error_kind", "verification_request")
			}
		} else {
			u.sendWelcome(user.Email, user.FullName)
		}
	})
	return user, nil
}

func (u *authUsecase) Login(ctx context.Context, req *domain.AuthRequest) (*domain.TokenResponse, error) {
	if u.attempts != nil {
		if blocked, err := u.attempts.LoginBlocked(ctx, req.Email); err != nil {
			return nil, err
		} else if blocked {
			return nil, ErrLoginThrottled
		}
	}
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return nil, err
	}
	if user == nil {
		if u.attempts != nil {
			if err := u.attempts.LoginFailed(ctx, req.Email); err != nil {
				return nil, err
			}
		}
		return nil, ErrInvalidCredentials
	}

	if !user.IsActive {
		return nil, ErrAccountDisabled
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		if u.attempts != nil {
			if err := u.attempts.LoginFailed(ctx, req.Email); err != nil {
				return nil, err
			}
		}
		return nil, ErrInvalidCredentials
	}

	if u.attempts != nil {
		if err := u.attempts.LoginSucceeded(ctx, user.Email); err != nil {
			return nil, err
		}
	}
	pair, err := u.generateTokenPair(ctx, user)
	if err != nil {
		return nil, err
	}
	// A reset/change that landed while this login was verifying the OLD password must not leave a session behind.
	// The password is written before the final cutoff, so either this re-read sees the new hash (refuse and revoke),
	// or the cutoff is set after this token's iat and covers it.
	current, err := u.userRepo.GetUserByID(ctx, user.ID)
	if err != nil || current == nil || current.PasswordHash != user.PasswordHash {
		u.revokeIssued(ctx, pair.RefreshToken)
		if err != nil {
			return nil, err
		}
		return nil, ErrInvalidCredentials
	}
	return pair, nil
}

func (u *authUsecase) GoogleLogin(ctx context.Context, code string) (*domain.TokenResponse, error) {
	if u.oauthCfg == nil {
		return nil, errors.New("oauth is not configured")
	}

	token, err := u.oauthCfg.Exchange(ctx, code)
	if err != nil {
		return nil, errors.New("failed to exchange token")
	}

	client := u.oauthCfg.Client(ctx, token)
	resp, err := client.Get("https://www.googleapis.com/oauth2/v2/userinfo")
	if err != nil {
		return nil, errors.New("failed to get user info")
	}
	defer resp.Body.Close()

	var userInfo struct {
		ID            string `json:"id"`
		VerifiedEmail bool   `json:"verified_email"`
		Email         string `json:"email"`
		Name          string `json:"name"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&userInfo); err != nil {
		return nil, errors.New("failed to parse user info")
	}

	if !userInfo.VerifiedEmail {
		return nil, errors.New("google email is not verified")
	}
	if userInfo.Email == "" {
		return nil, errors.New("google account has no email")
	}

	user, err := u.userRepo.GetUserByEmail(ctx, userInfo.Email)
	if err != nil {
		return nil, err
	}

	if user == nil {
		// Create new user
		user = &domain.User{
			Email:    userInfo.Email,
			GoogleID: &userInfo.ID,
			FullName: userInfo.Name,
		}
		if err := u.userRepo.CreateUser(ctx, user); err != nil {
			return nil, err
		}
	} else {
		// A password chosen before email ownership was proved must never become
		// a verified credential through automatic OAuth account linking.
		if user.EmailVerifiedAt == nil && user.PasswordHash != "" {
			return nil, errors.New("Vui lòng xác minh email hoặc đặt lại mật khẩu trước khi đăng nhập Google")
		}
	}

	if !user.IsActive {
		return nil, ErrAccountDisabled
	}

	if u.security != nil {
		if err := u.security.VerifyGoogleEmail(ctx, user.ID, user.Email); err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		user.EmailVerifiedAt = &now
	}
	return u.generateTokenPair(ctx, user)
}

func (u *authUsecase) Refresh(ctx context.Context, refreshToken string) (*domain.TokenResponse, error) {
	claims, err := u.parseToken(refreshToken)
	if err != nil {
		if errors.Is(err, ErrSigningKeyMissing) {
			return nil, err
		}
		return nil, ErrInvalidToken
	}

	tokenID, ok := claims["jti"].(string)
	if !ok || tokenID == "" {
		return nil, ErrInvalidToken
	}

	if revoked, err := u.issuedBeforeSessionReset(ctx, claims); err != nil {
		return nil, err
	} else if revoked {
		return nil, ErrTokenRevoked
	}

	// Revoke the old refresh token (rotation)
	if err := u.tokenRepo.RevokeRefreshToken(ctx, tokenID); err != nil {
		if err.Error() == "token already revoked" {
			return nil, ErrTokenRevoked
		}
		return nil, err
	}

	userID, ok := claims["user_id"].(string)
	if !ok {
		return nil, ErrInvalidToken
	}

	user, err := u.userRepo.GetUserByID(ctx, userID)
	if err != nil || user == nil {
		return nil, ErrInvalidToken
	}

	if u.attempts != nil {
		if err := u.attempts.LoginSucceeded(ctx, user.Email); err != nil {
			return nil, err
		}
	}
	pair, err := u.generateTokenPair(ctx, user)
	if err != nil {
		return nil, err
	}
	// A password change/reset may have set the cutoff between the check above and now. The new token was issued
	// BEFORE this second read, so if the cutoff appears later it is later than the new token's iat_ms and the
	// cutoff applies to it; if it is already there, refuse and revoke what was just issued.
	if revoked, err := u.issuedBeforeSessionReset(ctx, claims); err != nil || revoked {
		u.revokeIssued(ctx, pair.RefreshToken)
		if err != nil {
			return nil, err
		}
		return nil, ErrTokenRevoked
	}
	return pair, nil
}

// revokeIssued drops a refresh token that was issued and must not be handed out (best effort: the cutoff
// covers it anyway).
func (u *authUsecase) revokeIssued(ctx context.Context, refreshToken string) {
	claims, err := u.parseToken(refreshToken)
	if err != nil {
		return
	}
	if id, _ := claims["jti"].(string); id != "" {
		_ = u.tokenRepo.RevokeRefreshToken(ctx, id)
	}
}

func (u *authUsecase) Revoke(ctx context.Context, refreshToken string) error {
	claims, err := u.parseToken(refreshToken)
	if err != nil {
		if errors.Is(err, ErrSigningKeyMissing) {
			return err
		}
		return ErrInvalidToken
	}

	tokenID, ok := claims["jti"].(string)
	if !ok || tokenID == "" {
		return ErrInvalidToken
	}

	return u.tokenRepo.RevokeRefreshToken(ctx, tokenID)
}

// generateTokenPair creates both access and refresh tokens for the given user.
func (u *authUsecase) generateTokenPair(ctx context.Context, user *domain.User) (*domain.TokenResponse, error) {
	// Every issuance path, including refresh after rotation, must honor account disablement.
	if user == nil || !user.IsActive {
		return nil, ErrAccountDisabled
	}
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return nil, ErrSigningKeyMissing
	}

	workspaceAccess, err := u.userRepo.ListWorkspaceAccess(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	tenantIDs := make([]string, 0, len(workspaceAccess))
	tenantRoles := make(map[string]string, len(workspaceAccess))
	for _, access := range workspaceAccess {
		tenantID := strings.TrimSpace(access.TenantID)
		role := strings.TrimSpace(access.Role)
		if tenantID == "" || role == "" {
			continue
		}
		tenantIDs = append(tenantIDs, tenantID)
		tenantRoles[tenantID] = role
	}

	now := time.Now()

	// Access token — short-lived, carries identity
	accessClaims := jwt.MapClaims{
		"email_verified": user.EmailVerifiedAt != nil,
		"legal_version":  user.LegalVersion,
		"user_id":        user.ID,
		"email":          user.Email,
		"token_type":     "access",
		"sub":            user.ID,
		"iat":            now.Unix(),
		"iat_ms":         now.UnixMilli(),
		"exp":            now.Add(u.cfg.AccessTTL).Unix(),
		"tenant_ids":     tenantIDs,
		"tenant_roles":   tenantRoles,
	}
	u.addIdentityClaims(accessClaims)
	accessToken := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims)
	accessStr, err := accessToken.SignedString([]byte(u.cfg.Secret))
	if err != nil {
		return nil, err
	}

	// Refresh token — longer-lived, has unique ID for revocation
	refreshID := uuid.New().String()
	refreshExp := now.Add(u.cfg.RefreshTTL)
	refreshClaims := jwt.MapClaims{
		"user_id":    user.ID,
		"token_type": "refresh",
		"sub":        user.ID,
		"jti":        refreshID,
		"iat":        now.Unix(),
		"iat_ms":     now.UnixMilli(),
		"exp":        refreshExp.Unix(),
	}
	u.addIdentityClaims(refreshClaims)
	refreshToken := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshClaims)
	refreshStr, err := refreshToken.SignedString([]byte(u.cfg.Secret))
	if err != nil {
		return nil, err
	}

	// Persist the refresh token ID for revocation tracking
	if err := u.tokenRepo.StoreRefreshToken(ctx, refreshID, user.ID, refreshExp); err != nil {
		return nil, err
	}

	return &domain.TokenResponse{
		AccessToken:  accessStr,
		RefreshToken: refreshStr,
		ExpiresIn:    int64(u.cfg.AccessTTL.Seconds()),
	}, nil
}

// parseToken validates a JWT string and returns the claims.
func (u *authUsecase) parseToken(tokenStr string) (jwt.MapClaims, error) {
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return nil, ErrSigningKeyMissing
	}

	parserOptions := []jwt.ParserOption{jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()})}
	if issuer := strings.TrimSpace(u.cfg.Issuer); issuer != "" {
		parserOptions = append(parserOptions, jwt.WithIssuer(issuer))
	}
	if audience := strings.TrimSpace(u.cfg.Audience); audience != "" {
		parserOptions = append(parserOptions, jwt.WithAudience(audience))
	}

	token, err := jwt.Parse(tokenStr, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(u.cfg.Secret), nil
	}, parserOptions...)
	if err != nil || !token.Valid {
		return nil, ErrInvalidToken
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, ErrInvalidToken
	}
	tokenType, _ := claims["token_type"].(string)
	if tokenType == "access" || (u.cfg.RequireTokenType && tokenType != "refresh") {
		return nil, ErrInvalidToken
	}
	return claims, nil
}

func (u *authUsecase) addIdentityClaims(claims jwt.MapClaims) {
	if issuer := strings.TrimSpace(u.cfg.Issuer); issuer != "" {
		claims["iss"] = issuer
	}
	if audience := strings.TrimSpace(u.cfg.Audience); audience != "" {
		claims["aud"] = audience
	}
}

// issuedBeforeSessionReset reports whether the refresh token predates the user's last "sign out everywhere"
// (password change or reset). Tokens without iat_ms (issued before this existed) fall back to second precision.
func (u *authUsecase) issuedBeforeSessionReset(ctx context.Context, claims jwt.MapClaims) (bool, error) {
	userID, _ := claims["user_id"].(string)
	validAfter, err := u.tokenRepo.TokensValidAfter(ctx, userID)
	if err != nil {
		return false, err
	}
	if validAfter.IsZero() {
		return false, nil
	}
	issuedMs, ok := claims["iat_ms"].(float64)
	if !ok {
		iat, _ := claims["iat"].(float64)
		issuedMs = iat * 1000
	}
	return int64(issuedMs) <= validAfter.UnixMilli(), nil
}

// signOutEverywhere invalidates every refresh token issued up to and including now (the cutoff only moves forward).
func (u *authUsecase) signOutEverywhere(ctx context.Context, userID string) (time.Time, error) {
	at := time.Now()
	return at, u.tokenRepo.SetTokensValidAfter(ctx, userID, at, u.cfg.RefreshTTL+time.Hour)
}

// ForgotPassword never lets the caller tell whether the account exists: lookup, storage and send failures are
// logged and swallowed, and OTP generation, storage and mail run off the request path.
func (u *authUsecase) ForgotPassword(ctx context.Context, req *domain.ForgotPasswordRequest) error {
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return ErrSigningKeyMissing // configuration error, identical for every email
	}
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		slog.Error("forgot-password lookup failed", "error_kind", "user_lookup")
		return nil
	}
	if user == nil {
		return nil
	}
	// The caller's request ends here for an existing and an unknown account alike (one lookup, same time).
	// Everything else runs detached from the request.
	email := user.Email
	u.async(func() { u.issueResetOTP(context.WithoutCancel(ctx), email) })
	return nil
}

func (u *authUsecase) issueResetOTP(ctx context.Context, email string) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		slog.Error("forgot-password otp generation failed", "error_kind", "otp_generation")
		return
	}
	otp := fmt.Sprintf("%06d", n.Int64())
	if err := u.tokenRepo.StoreOTP(ctx, email, hashOTP(u.cfg.Secret, email, otp), time.Now().Add(5*time.Minute)); err != nil {
		slog.Error("forgot-password otp store failed", "error_kind", "otp_store")
		return
	}

	u.sendResetOTP(email, otp)
}

func (u *authUsecase) ResetPassword(ctx context.Context, req *domain.ResetPasswordRequest) error {
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return ErrSigningKeyMissing
	}
	// One atomic compare-and-delete: a code works once, and wrong guesses are counted per code.
	ok, err := u.tokenRepo.ConsumeOTP(ctx, req.Email, hashOTP(u.cfg.Secret, req.Email, req.OTP), maxOTPAttempts)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidOTP
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return err
	}
	if user == nil {
		return ErrUserNotFound
	}
	// Sessions first: if the password write then fails the user is only signed out, never left with old sessions.
	if _, err := u.signOutEverywhere(ctx, user.ID); err != nil {
		return err
	}
	if err := u.userRepo.UpdatePassword(ctx, user.ID, string(hashed)); err != nil {
		return err
	}
	// The OTP went to this mailbox, so a successful reset proves ownership; the old pre-registration password is gone.
	if user.EmailVerifiedAt == nil && u.security != nil {
		if err := u.security.VerifyGoogleEmail(ctx, user.ID, user.Email); err != nil {
			return err
		}
	}
	// And again after the write, which also covers a login that verified the old password before it (see Login).
	if _, err = u.signOutEverywhere(ctx, user.ID); err != nil {
		return err
	}
	u.async(func() { u.sendPasswordChanged(user.Email, user.FullName) })
	return nil
}

// accessUser returns the active user proven by a valid access token.
func (u *authUsecase) accessUser(ctx context.Context, accessToken string) (*domain.User, error) {
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return nil, ErrSigningKeyMissing
	}
	options := []jwt.ParserOption{jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()})}
	if issuer := strings.TrimSpace(u.cfg.Issuer); issuer != "" {
		options = append(options, jwt.WithIssuer(issuer))
	}
	if audience := strings.TrimSpace(u.cfg.Audience); audience != "" {
		options = append(options, jwt.WithAudience(audience))
	}
	token, err := jwt.Parse(accessToken, func(*jwt.Token) (interface{}, error) { return []byte(u.cfg.Secret), nil }, options...)
	if err != nil || !token.Valid {
		return nil, ErrInvalidToken
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, ErrInvalidToken
	}
	if tokenType, _ := claims["token_type"].(string); tokenType != "access" {
		return nil, ErrInvalidToken
	}
	if revoked, err := u.issuedBeforeSessionReset(ctx, claims); err != nil {
		return nil, err
	} else if revoked {
		return nil, ErrTokenRevoked
	}
	userID, _ := claims["user_id"].(string)
	user, err := u.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrInvalidToken
	}
	if !user.IsActive {
		return nil, ErrAccountDisabled
	}
	return user, nil
}

func meOf(user *domain.User) *domain.MeResponse {
	return &domain.MeResponse{
		ID: user.ID, Email: user.Email, FullName: user.FullName,
		EmailVerified: user.EmailVerifiedAt != nil, LegalVersion: user.LegalVersion, RequiredLegalVersion: CurrentLegalVersion,
		HasPassword: user.PasswordHash != "", CreatedAt: user.CreatedAt,
	}
}

func (u *authUsecase) GetMe(ctx context.Context, accessToken string) (*domain.MeResponse, error) {
	user, err := u.accessUser(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	me := meOf(user)
	if name, err := u.tokenRepo.PendingWorkspaceName(ctx, user.ID); err == nil {
		me.PendingWorkspaceName = name
	}
	return me, nil
}

func (u *authUsecase) UpdateMe(ctx context.Context, accessToken string, req *domain.UpdateMeRequest) (*domain.MeResponse, error) {
	user, err := u.accessUser(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	if err := u.userRepo.UpdateFullName(ctx, user.ID, req.FullName); err != nil {
		return nil, err
	}
	user.FullName = req.FullName
	return meOf(user), nil
}

// ChangePassword needs the current password, signs every other session out, and returns a fresh token pair so
// the caller's own session continues.
func (u *authUsecase) ChangePassword(ctx context.Context, accessToken string, req *domain.ChangePasswordRequest) (*domain.TokenResponse, error) {
	user, err := u.accessUser(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	if user.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.CurrentPassword)) != nil {
		return nil, ErrWrongPassword
	}
	if req.NewPassword == req.CurrentPassword {
		return nil, ErrPasswordUnchanged
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	if _, err := u.signOutEverywhere(ctx, user.ID); err != nil {
		return nil, err
	}
	// Compare-and-set against the hash that was just verified: if a reset completed meanwhile, this stale change
	// must not overwrite it.
	applied, err := u.userRepo.UpdatePasswordIf(ctx, user.ID, user.PasswordHash, string(hashed))
	if err != nil {
		return nil, err
	}
	if !applied {
		return nil, ErrWrongPassword
	}
	cutoff, err := u.signOutEverywhere(ctx, user.ID) // after the write, see ResetPassword
	if err != nil {
		return nil, err
	}
	// The caller's own fresh session must be issued strictly after the cutoff (the cutoff is inclusive).
	time.Sleep(time.Until(cutoff.Add(2 * time.Millisecond)))
	u.async(func() { u.sendPasswordChanged(user.Email, user.FullName) })
	return u.generateTokenPair(ctx, user)
}
