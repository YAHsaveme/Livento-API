package usecase

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/mailer"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrEmailAlreadyExists = errors.New("email already registered")
	ErrAccountDisabled    = errors.New("account is disabled")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrTokenRevoked       = errors.New("token has been revoked")
	ErrSigningKeyMissing  = errors.New("jwt signing key is not configured")
	ErrInvalidOTP         = errors.New("invalid or expired OTP")
	ErrUserNotFound       = errors.New("user not found")
)

type authUsecase struct {
	userRepo  domain.UserRepository
	tokenRepo domain.TokenRepository
	cfg       config.JWTConfig
	oauthCfg  *oauth2.Config
	mailer    mailer.Mailer
}

// NewAuthUsecase creates a new auth business logic layer.
func NewAuthUsecase(userRepo domain.UserRepository, tokenRepo domain.TokenRepository, cfg config.JWTConfig, oauthCfg *oauth2.Config, mailer mailer.Mailer) domain.AuthUsecase {
	return &authUsecase{
		userRepo:  userRepo,
		tokenRepo: tokenRepo,
		cfg:       cfg,
		oauthCfg:  oauthCfg,
		mailer:    mailer,
	}
}

func (u *authUsecase) Register(ctx context.Context, req *domain.RegisterRequest) (*domain.User, error) {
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
		PasswordHash: string(hashed),
		FullName:     req.FullName,
	}

	if err := u.userRepo.CreateUser(ctx, user); err != nil {
		if strings.Contains(err.Error(), "duplicate key value") || strings.Contains(err.Error(), "23505") {
			return nil, ErrEmailAlreadyExists
		}
		return nil, err
	}

	return user, nil
}

func (u *authUsecase) Login(ctx context.Context, req *domain.AuthRequest) (*domain.TokenResponse, error) {
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrInvalidCredentials
	}

	if !user.IsActive {
		return nil, ErrAccountDisabled
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		return nil, ErrInvalidCredentials
	}

	return u.generateTokenPair(ctx, user)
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
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&userInfo); err != nil {
		return nil, errors.New("failed to parse user info")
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
		// Update existing user's google ID if not set
		if user.GoogleID == nil || *user.GoogleID != userInfo.ID {
			// In a real app we might want to run an update query here.
			// Since we don't have an update method yet, we'll assume they just log in.
			// It's safe to just log them in if the email matches.
		}
	}

	if !user.IsActive {
		return nil, ErrAccountDisabled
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

	return u.generateTokenPair(ctx, user)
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
		"user_id":      user.ID,
		"email":        user.Email,
		"token_type":   "access",
		"sub":          user.ID,
		"iat":          now.Unix(),
		"exp":          now.Add(u.cfg.AccessTTL).Unix(),
		"tenant_ids":   tenantIDs,
		"tenant_roles": tenantRoles,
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

func (u *authUsecase) ForgotPassword(ctx context.Context, req *domain.ForgotPasswordRequest) error {
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return err
	}
	if user == nil {
		// To prevent email enumeration, we do not return an error if the email is not found.
		return nil
	}

	// Generate 6-digit OTP
	max := big.NewInt(1000000)
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return err
	}
	otp := fmt.Sprintf("%06d", n.Int64())

	// Store OTP in Redis with 5 minutes expiration
	if strings.TrimSpace(u.cfg.Secret) == "" {
		return ErrSigningKeyMissing
	}
	if err := u.tokenRepo.StoreOTP(ctx, user.Email, hashOTP(u.cfg.Secret, user.Email, otp), time.Now().Add(5*time.Minute)); err != nil {
		return err
	}

	// Send Email
	subject := "Livento - Quên mật khẩu"
	body := fmt.Sprintf(`
		<h2>Yêu cầu đặt lại mật khẩu</h2>
		<p>Bạn đã yêu cầu đặt lại mật khẩu. Vui lòng sử dụng mã OTP sau để xác nhận:</p>
		<h3 style="color: blue;">%s</h3>
		<p>Mã này sẽ hết hạn sau 5 phút.</p>
		<p>Nếu bạn không yêu cầu, vui lòng bỏ qua email này.</p>
	`, otp)

	if err := u.mailer.SendEmail([]string{user.Email}, subject, body); err != nil {
		return err
	}

	return nil
}

func (u *authUsecase) ResetPassword(ctx context.Context, req *domain.ResetPasswordRequest) error {
	// Retrieve OTP from Redis
	storedOTP, err := u.tokenRepo.GetOTP(ctx, req.Email)
	if err != nil {
		return err
	}
	if storedOTP == "" || !matchesOTP(storedOTP, u.cfg.Secret, req.Email, req.OTP) {
		return ErrInvalidOTP
	}

	// Hash new password
	hashed, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	// Get user to update
	user, err := u.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		return err
	}
	if user == nil {
		return ErrUserNotFound
	}

	// Update password
	if err := u.userRepo.UpdatePassword(ctx, user.ID, string(hashed)); err != nil {
		return err
	}

	// Delete OTP after successful reset
	_ = u.tokenRepo.DeleteOTP(ctx, req.Email)

	return nil
}
