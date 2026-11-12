package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

type fakeAuthRepo struct {
	usersByEmail    map[string]*domain.User
	usersByID       map[string]*domain.User
	refreshTokens   map[string]refreshTokenRecord
	otps            map[string]string
	deletedOTPs     map[string]bool
	otpAttempts     map[string]int
	validAfter      map[string]time.Time
	workspaceAccess map[string][]domain.WorkspaceAccess
	pendingNames    map[string]string
	pendingNameErr  error

	createErr            error
	getByEmailErr        error
	getByIDErr           error
	updatePassErr        error
	storeRefreshErr      error
	revokeRefreshErr     error
	isRevokedErr         error
	storeOTPErr          error
	getOTPErr            error
	validAfterErr        error
	onStoreRefresh       func()
	beforeUpdatePassword func()
}

type refreshTokenRecord struct {
	userID    string
	expiresAt time.Time
	revoked   bool
}

func newFakeAuthRepo() *fakeAuthRepo {
	return &fakeAuthRepo{
		usersByEmail:    make(map[string]*domain.User),
		usersByID:       make(map[string]*domain.User),
		refreshTokens:   make(map[string]refreshTokenRecord),
		otps:            make(map[string]string),
		deletedOTPs:     make(map[string]bool),
		otpAttempts:     make(map[string]int),
		validAfter:      make(map[string]time.Time),
		workspaceAccess: make(map[string][]domain.WorkspaceAccess),
	}
}

func (r *fakeAuthRepo) CreateUser(_ context.Context, user *domain.User) error {
	if r.createErr != nil {
		return r.createErr
	}
	if user.ID == "" {
		user.ID = "user-" + user.Email
	}
	user.IsActive = true
	user.CreatedAt = time.Now().UTC()
	user.UpdatedAt = user.CreatedAt
	r.usersByEmail[user.Email] = user
	r.usersByID[user.ID] = user
	return nil
}

func (r *fakeAuthRepo) GetUserByEmail(_ context.Context, email string) (*domain.User, error) {
	if r.getByEmailErr != nil {
		return nil, r.getByEmailErr
	}
	return r.usersByEmail[email], nil
}

func (r *fakeAuthRepo) GetUserByGoogleID(_ context.Context, googleID string) (*domain.User, error) {
	if r.getByEmailErr != nil {
		return nil, r.getByEmailErr
	}
	for _, user := range r.usersByEmail {
		if user.GoogleID != nil && *user.GoogleID == googleID {
			return user, nil
		}
	}
	return nil, nil
}

func (r *fakeAuthRepo) GetUserByID(_ context.Context, id string) (*domain.User, error) {
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	return r.usersByID[id], nil
}

func (r *fakeAuthRepo) ListWorkspaceAccess(_ context.Context, userID string) ([]domain.WorkspaceAccess, error) {
	return append([]domain.WorkspaceAccess(nil), r.workspaceAccess[userID]...), nil
}

func (r *fakeAuthRepo) UpdatePassword(_ context.Context, id string, newPasswordHash string) error {
	if r.updatePassErr != nil {
		return r.updatePassErr
	}
	user := r.usersByID[id]
	if user == nil {
		return nil
	}
	user.PasswordHash = newPasswordHash
	user.UpdatedAt = time.Now().UTC()
	return nil
}

func (r *fakeAuthRepo) StoreRefreshToken(_ context.Context, tokenID string, userID string, expiresAt time.Time) error {
	if r.storeRefreshErr != nil {
		return r.storeRefreshErr
	}
	r.refreshTokens[tokenID] = refreshTokenRecord{userID: userID, expiresAt: expiresAt}
	if r.onStoreRefresh != nil {
		r.onStoreRefresh()
	}
	return nil
}

func (r *fakeAuthRepo) RevokeRefreshToken(_ context.Context, tokenID string) error {
	if r.revokeRefreshErr != nil {
		return r.revokeRefreshErr
	}
	record, ok := r.refreshTokens[tokenID]
	if !ok || record.revoked {
		return errors.New("token already revoked")
	}
	record.revoked = true
	r.refreshTokens[tokenID] = record
	return nil
}

func (r *fakeAuthRepo) IsRefreshTokenRevoked(_ context.Context, tokenID string) (bool, error) {
	if r.isRevokedErr != nil {
		return false, r.isRevokedErr
	}
	record, ok := r.refreshTokens[tokenID]
	if !ok {
		return true, nil
	}
	return record.revoked, nil
}

func (r *fakeAuthRepo) StoreOTP(_ context.Context, email string, otp string, _ time.Time) error {
	if r.storeOTPErr != nil {
		return r.storeOTPErr
	}
	r.otps[email] = otp
	delete(r.deletedOTPs, email)
	return nil
}

// ConsumeOTP mirrors the Redis script: compare + delete on match, count wrong guesses, delete at the limit.
func (r *fakeAuthRepo) ConsumeOTP(_ context.Context, email string, otpHash string, maxAttempts int) (bool, error) {
	if r.getOTPErr != nil {
		return false, r.getOTPErr
	}
	stored, ok := r.otps[email]
	if !ok {
		return false, nil
	}
	if stored == otpHash {
		delete(r.otps, email)
		delete(r.otpAttempts, email)
		r.deletedOTPs[email] = true
		return true, nil
	}
	r.otpAttempts[email]++
	if r.otpAttempts[email] >= maxAttempts {
		delete(r.otps, email)
		delete(r.otpAttempts, email)
	}
	return false, nil
}

func (r *fakeAuthRepo) SetTokensValidAfter(_ context.Context, userID string, after time.Time, _ time.Duration) error {
	if r.validAfterErr != nil {
		return r.validAfterErr
	}
	if after.After(r.validAfter[userID]) {
		r.validAfter[userID] = after
	}
	return nil
}

func (r *fakeAuthRepo) TokensValidAfter(_ context.Context, userID string) (time.Time, error) {
	return r.validAfter[userID], nil
}

func (r *fakeAuthRepo) UpdatePasswordIf(_ context.Context, id string, oldHash, newHash string) (bool, error) {
	if r.beforeUpdatePassword != nil {
		r.beforeUpdatePassword()
	}
	if r.updatePassErr != nil {
		return false, r.updatePassErr
	}
	user := r.usersByID[id]
	if user == nil || user.PasswordHash != oldHash {
		return false, nil
	}
	user.PasswordHash = newHash
	user.UpdatedAt = time.Now().UTC()
	return true, nil
}

func (r *fakeAuthRepo) UpdateFullName(_ context.Context, id string, fullName string) error {
	if user := r.usersByID[id]; user != nil {
		user.FullName = fullName
	}
	return nil
}

type fakeMailer struct {
	sentTo  []string
	subject string
	body    string
	err     error
}

func (m *fakeMailer) SendEmail(to []string, subject string, body string) error {
	m.sentTo = append([]string(nil), to...)
	m.subject = subject
	m.body = body
	return m.err
}

func newTestAuthUsecase(repo *fakeAuthRepo) domain.AuthUsecase {
	return NewAuthUsecase(repo, repo, testJWTConfig(), nil, &fakeMailer{})
}

func TestRegisterCreatesActiveUserWithHashedPassword(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)

	user, err := uc.Register(context.Background(), &domain.RegisterRequest{
		Email:    "user@example.com",
		Password: "plain-password",
		FullName: "Test User",
	})
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	if user.Email != "user@example.com" || user.FullName != "Test User" {
		t.Fatalf("user = %#v", user)
	}
	if user.PasswordHash == "" || user.PasswordHash == "plain-password" {
		t.Fatalf("password hash was not stored securely: %q", user.PasswordHash)
	}
	if !user.IsActive {
		t.Fatal("registered user should be active after repository persistence")
	}
}

func TestRegisterRejectsDuplicateEmail(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)

	_, err := uc.Register(context.Background(), &domain.RegisterRequest{Email: "dup@example.com", Password: "secret"})
	if err != nil {
		t.Fatalf("first Register() error = %v", err)
	}

	_, err = uc.Register(context.Background(), &domain.RegisterRequest{Email: "dup@example.com", Password: "secret"})
	if !errors.Is(err, ErrEmailAlreadyExists) {
		t.Fatalf("Register() error = %v, want ErrEmailAlreadyExists", err)
	}
}

func TestRegisterReturnsRepositoryLookupError(t *testing.T) {
	repo := newFakeAuthRepo()
	repo.getByEmailErr = errors.New("database unavailable")
	uc := newTestAuthUsecase(repo)

	_, err := uc.Register(context.Background(), &domain.RegisterRequest{Email: "user@example.com", Password: "secret"})
	if err == nil || err.Error() != "database unavailable" {
		t.Fatalf("Register() error = %v, want repository error", err)
	}
}

func TestLoginReturnsTokenPairAndStoresRefreshToken(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{Email: "login@example.com", Password: "secret"})
	repo.workspaceAccess["user-login@example.com"] = []domain.WorkspaceAccess{{TenantID: "tenant-1", Role: "owner"}}

	tokens, err := uc.Login(context.Background(), &domain.AuthRequest{Email: "login@example.com", Password: "secret"})
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	accessClaims := parseJWT(t, tokens.AccessToken)
	if accessClaims["user_id"] == "" || accessClaims["email"] != "login@example.com" {
		t.Fatalf("access claims = %#v", accessClaims)
	}
	if accessClaims["token_type"] != "access" || accessClaims["iss"] != "livento-auth" {
		t.Fatalf("access token identity claims = %#v", accessClaims)
	}
	tenantIDs, _ := accessClaims["tenant_ids"].([]any)
	tenantRoles, _ := accessClaims["tenant_roles"].(map[string]any)
	if len(tenantIDs) != 1 || tenantIDs[0] != "tenant-1" || tenantRoles["tenant-1"] != "owner" {
		t.Fatalf("workspace access claims = %#v", accessClaims)
	}

	refreshClaims := parseJWT(t, tokens.RefreshToken)
	if refreshClaims["token_type"] != "refresh" {
		t.Fatalf("refresh token type = %#v", refreshClaims)
	}
	jti, _ := refreshClaims["jti"].(string)
	if jti == "" {
		t.Fatalf("refresh claims missing jti: %#v", refreshClaims)
	}
	if len(repo.refreshTokens) != 1 || repo.refreshTokens[jti].revoked {
		t.Fatalf("refresh token store = %#v", repo.refreshTokens)
	}
	if tokens.ExpiresIn != int64(testJWTConfig().AccessTTL.Seconds()) {
		t.Fatalf("ExpiresIn = %d", tokens.ExpiresIn)
	}
}

func TestLoginRejectsInvalidCredentialsAndDisabledAccount(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{Email: "login@example.com", Password: "secret"})

	tests := []struct {
		name string
		req  domain.AuthRequest
		want error
	}{
		{name: "missing user", req: domain.AuthRequest{Email: "missing@example.com", Password: "secret"}, want: ErrInvalidCredentials},
		{name: "wrong password", req: domain.AuthRequest{Email: "login@example.com", Password: "wrong"}, want: ErrInvalidCredentials},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := uc.Login(context.Background(), &tt.req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Login() error = %v, want %v", err, tt.want)
			}
		})
	}

	repo.usersByEmail["login@example.com"].IsActive = false
	_, err := uc.Login(context.Background(), &domain.AuthRequest{Email: "login@example.com", Password: "secret"})
	if !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("Login() disabled error = %v, want ErrAccountDisabled", err)
	}
}

func TestRefreshRotatesTokenAndRejectsOldToken(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{Email: "refresh@example.com", Password: "secret"})
	tokens, _ := uc.Login(context.Background(), &domain.AuthRequest{Email: "refresh@example.com", Password: "secret"})
	oldJTI := parseJWT(t, tokens.RefreshToken)["jti"].(string)

	newTokens, err := uc.Refresh(context.Background(), tokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if newTokens.RefreshToken == "" || newTokens.RefreshToken == tokens.RefreshToken {
		t.Fatal("Refresh() should return a new refresh token")
	}
	if !repo.refreshTokens[oldJTI].revoked {
		t.Fatal("old refresh token should be revoked during rotation")
	}

	_, err = uc.Refresh(context.Background(), tokens.RefreshToken)
	if !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("Refresh() old token error = %v, want ErrTokenRevoked", err)
	}
}

func TestRefreshRejectsMalformedRevokedAndUnknownUserTokens(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)

	if _, err := uc.Refresh(context.Background(), "not-a-token"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Refresh() malformed error = %v, want ErrInvalidToken", err)
	}

	tokenWithoutJTI := signClaims(t, jwt.MapClaims{"user_id": "user-1", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := uc.Refresh(context.Background(), tokenWithoutJTI); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Refresh() without jti error = %v, want ErrInvalidToken", err)
	}

	unknownUserToken := signClaims(t, jwt.MapClaims{
		"user_id": "missing-user",
		"jti":     "known-token",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	repo.refreshTokens["known-token"] = refreshTokenRecord{userID: "missing-user"}
	if _, err := uc.Refresh(context.Background(), unknownUserToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Refresh() unknown user error = %v, want ErrInvalidToken", err)
	}
}

func TestRevokeMarksRefreshTokenRevoked(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{Email: "revoke@example.com", Password: "secret"})
	tokens, _ := uc.Login(context.Background(), &domain.AuthRequest{Email: "revoke@example.com", Password: "secret"})
	jti := parseJWT(t, tokens.RefreshToken)["jti"].(string)

	if err := uc.Revoke(context.Background(), tokens.RefreshToken); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if !repo.refreshTokens[jti].revoked {
		t.Fatal("refresh token should be revoked")
	}
}

func TestRevokeRejectsInvalidToken(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)

	if err := uc.Revoke(context.Background(), "bad-token"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Revoke() error = %v, want ErrInvalidToken", err)
	}
}

func TestForgotPasswordStoresOTPAndSendsMailWithoutLeakingMissingUsers(t *testing.T) {
	repo := newFakeAuthRepo()
	mailer := &fakeMailer{}
	uc := newSyncUsecase(repo, mailer)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{
		Email:    "reset@example.com",
		Password: "old-password",
	})

	if err := uc.ForgotPassword(context.Background(), &domain.ForgotPasswordRequest{Email: "reset@example.com"}); err != nil {
		t.Fatalf("ForgotPassword() error = %v", err)
	}
	otpHash := repo.otps["reset@example.com"]
	if len(otpHash) != 64 {
		t.Fatalf("stored OTP hash length = %d, want SHA-256 hex", len(otpHash))
	}
	if len(mailer.sentTo) != 1 || mailer.sentTo[0] != "reset@example.com" {
		t.Fatalf("mailer recipients = %#v", mailer.sentTo)
	}
	if mailer.subject == "" || mailer.body == "" {
		t.Fatal("mailer subject/body should be populated")
	}

	if err := uc.ForgotPassword(context.Background(), &domain.ForgotPasswordRequest{Email: "missing@example.com"}); err != nil {
		t.Fatalf("ForgotPassword() missing user error = %v, want nil to prevent enumeration", err)
	}
	if _, ok := repo.otps["missing@example.com"]; ok {
		t.Fatal("missing users should not receive stored OTPs")
	}
}

func TestResetPasswordValidatesOTPUpdatesPasswordAndDeletesOTP(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	_, _ = uc.Register(context.Background(), &domain.RegisterRequest{
		Email:    "reset@example.com",
		Password: "old-password",
	})
	oldHash := repo.usersByEmail["reset@example.com"].PasswordHash
	repo.otps["reset@example.com"] = hashOTP(testJWTConfig().Secret, "reset@example.com", "123456")

	err := uc.ResetPassword(context.Background(), &domain.ResetPasswordRequest{
		Email:       "reset@example.com",
		OTP:         "123456",
		NewPassword: "new-password",
	})
	if err != nil {
		t.Fatalf("ResetPassword() error = %v", err)
	}
	newHash := repo.usersByEmail["reset@example.com"].PasswordHash
	if newHash == "" || newHash == oldHash || newHash == "new-password" {
		t.Fatalf("password hash was not updated securely: old=%q new=%q", oldHash, newHash)
	}
	if _, ok := repo.otps["reset@example.com"]; ok {
		t.Fatal("OTP should be deleted after successful reset")
	}
	if !repo.deletedOTPs["reset@example.com"] {
		t.Fatal("DeleteOTP should be called after successful reset")
	}

	err = uc.ResetPassword(context.Background(), &domain.ResetPasswordRequest{
		Email:       "reset@example.com",
		OTP:         "123456",
		NewPassword: "another-password",
	})
	if err == nil || err.Error() != "invalid or expired OTP" {
		t.Fatalf("ResetPassword() reused OTP error = %v, want invalid or expired OTP", err)
	}
}

func testJWTConfig() config.JWTConfig {
	return config.JWTConfig{
		Secret:           "test-secret",
		Issuer:           "livento-auth",
		Audience:         "livento-api",
		RequireTokenType: true,
		AccessTTL:        15 * time.Minute,
		RefreshTTL:       7 * 24 * time.Hour,
	}
}

func parseJWT(t *testing.T, tokenString string) jwt.MapClaims {
	t.Helper()

	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
		return []byte(testJWTConfig().Secret), nil
	})
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		t.Fatalf("invalid token claims: %#v", token.Claims)
	}
	return claims
}

func signClaims(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()

	tokenString, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testJWTConfig().Secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return tokenString
}
