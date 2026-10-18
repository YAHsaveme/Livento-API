package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

// newSyncUsecase returns the concrete usecase with the mail send made synchronous for assertions.
func newSyncUsecase(repo *fakeAuthRepo, mail *fakeMailer) *authUsecase {
	uc := NewAuthUsecase(repo, repo, testJWTConfig(), nil, mail).(*authUsecase)
	uc.async = func(f func()) { f() }
	return uc
}

const accountPassword = "Old-password-123"

func registerAndLogin(t *testing.T, uc *authUsecase, email string) *domain.TokenResponse {
	t.Helper()
	ctx := context.Background()
	if _, err := uc.Register(ctx, &domain.RegisterRequest{Email: email, Password: accountPassword, FullName: "Old Name"}); err != nil {
		t.Fatal(err)
	}
	tokens, err := uc.Login(ctx, &domain.AuthRequest{Email: email, Password: accountPassword})
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

func TestForgotPasswordAnswersTheSameWhateverFails(t *testing.T) {
	ctx := context.Background()
	req := &domain.ForgotPasswordRequest{Email: "user@example.com"}

	// existing account, mail provider down: still nil, like an unknown account
	repo := newFakeAuthRepo()
	mail := &fakeMailer{err: errors.New("smtp down")}
	uc := newSyncUsecase(repo, mail)
	registerAndLogin(t, uc, "user@example.com")
	if err := uc.ForgotPassword(ctx, req); err != nil {
		t.Fatalf("smtp failure leaked: %v", err)
	}

	// existing account, OTP store down
	repo.storeOTPErr = errors.New("redis down")
	if err := uc.ForgotPassword(ctx, req); err != nil {
		t.Fatalf("redis failure leaked: %v", err)
	}

	// lookup failure
	repo.getByEmailErr = errors.New("db down")
	if err := uc.ForgotPassword(ctx, req); err != nil {
		t.Fatalf("lookup failure leaked: %v", err)
	}

	// unknown account
	repo.getByEmailErr = nil
	if err := uc.ForgotPassword(ctx, &domain.ForgotPasswordRequest{Email: "nobody@example.com"}); err != nil {
		t.Fatalf("unknown account answered differently: %v", err)
	}
}

func TestResetPasswordSignsEverySessionOutAndOtpWorksOnce(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	old := registerAndLogin(t, uc, "user@example.com")
	repo.otps["user@example.com"] = hashOTP(testJWTConfig().Secret, "user@example.com", "123456")

	time.Sleep(2 * time.Millisecond) // the old token is strictly older than the reset
	if err := uc.ResetPassword(ctx, &domain.ResetPasswordRequest{Email: "user@example.com", OTP: "123456", NewPassword: "New-password-456"}); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.Refresh(ctx, old.RefreshToken); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("a refresh token issued before the reset must not work: %v", err)
	}
	if _, err := uc.Login(ctx, &domain.AuthRequest{Email: "user@example.com", Password: "New-password-456"}); err != nil {
		t.Fatalf("login with the new password: %v", err)
	}
	if err := uc.ResetPassword(ctx, &domain.ResetPasswordRequest{Email: "user@example.com", OTP: "123456", NewPassword: "Third-password-789"}); !errors.Is(err, ErrInvalidOTP) {
		t.Fatalf("a used OTP must not work again: %v", err)
	}
}

func TestResetPasswordLocksTheOtpAfterTooManyWrongGuesses(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	registerAndLogin(t, uc, "user@example.com")
	repo.otps["user@example.com"] = hashOTP(testJWTConfig().Secret, "user@example.com", "123456")
	for i := 0; i < maxOTPAttempts; i++ {
		if err := uc.ResetPassword(ctx, &domain.ResetPasswordRequest{Email: "user@example.com", OTP: "000000", NewPassword: "New-password-456"}); !errors.Is(err, ErrInvalidOTP) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	if err := uc.ResetPassword(ctx, &domain.ResetPasswordRequest{Email: "user@example.com", OTP: "123456", NewPassword: "New-password-456"}); !errors.Is(err, ErrInvalidOTP) {
		t.Fatalf("the right code after %d wrong guesses must not work: %v", maxOTPAttempts, err)
	}
}

func TestResetPasswordWithoutSessionRevocationDoesNotChangeThePassword(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	registerAndLogin(t, uc, "user@example.com")
	before := repo.usersByEmail["user@example.com"].PasswordHash
	repo.otps["user@example.com"] = hashOTP(testJWTConfig().Secret, "user@example.com", "123456")
	repo.validAfterErr = errors.New("redis down")
	if err := uc.ResetPassword(ctx, &domain.ResetPasswordRequest{Email: "user@example.com", OTP: "123456", NewPassword: "New-password-456"}); err == nil {
		t.Fatal("must fail when the sessions cannot be revoked")
	}
	if repo.usersByEmail["user@example.com"].PasswordHash != before {
		t.Fatal("the password changed although the old sessions could not be revoked")
	}
}

func TestChangePasswordChecksTheCurrentPasswordAndSignsOutOtherSessions(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	first := registerAndLogin(t, uc, "user@example.com")
	second, err := uc.Login(ctx, &domain.AuthRequest{Email: "user@example.com", Password: accountPassword})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := uc.ChangePassword(ctx, first.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: "wrong", NewPassword: "New-password-456"}); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong current password: %v", err)
	}
	if _, err := uc.ChangePassword(ctx, first.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: accountPassword, NewPassword: accountPassword}); !errors.Is(err, ErrPasswordUnchanged) {
		t.Fatalf("same password: %v", err)
	}
	if _, err := uc.ChangePassword(ctx, first.RefreshToken, &domain.ChangePasswordRequest{CurrentPassword: accountPassword, NewPassword: "New-password-456"}); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("a refresh token must not authorize an account change: %v", err)
	}

	time.Sleep(2 * time.Millisecond)
	fresh, err := uc.ChangePassword(ctx, first.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: accountPassword, NewPassword: "New-password-456"})
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"first": first.RefreshToken, "other session": second.RefreshToken} {
		if _, err := uc.Refresh(ctx, token); !errors.Is(err, ErrTokenRevoked) {
			t.Fatalf("%s: a refresh token from before the change must not work: %v", name, err)
		}
	}
	if _, err := uc.Refresh(ctx, fresh.RefreshToken); err != nil {
		t.Fatalf("the caller's new session must keep working: %v", err)
	}
	if _, err := uc.Login(ctx, &domain.AuthRequest{Email: "user@example.com", Password: "New-password-456"}); err != nil {
		t.Fatalf("login with the new password: %v", err)
	}
}

func TestChangePasswordRefusesAnAccountWithoutAPassword(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	tokens := registerAndLogin(t, uc, "user@example.com")
	repo.usersByEmail["user@example.com"].PasswordHash = "" // Google-only account
	if _, err := uc.ChangePassword(ctx, tokens.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: "", NewPassword: "New-password-456"}); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("an account without a password: %v", err)
	}
}

func TestMeReadsAndUpdatesOnlyTheCallersAccount(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	mine := registerAndLogin(t, uc, "me@example.com")
	other := registerAndLogin(t, uc, "other@example.com")

	me, err := uc.GetMe(ctx, mine.AccessToken)
	if err != nil || me.Email != "me@example.com" || !me.HasPassword || me.FullName != "Old Name" {
		t.Fatalf("GetMe() = %+v, %v", me, err)
	}
	if _, err := uc.UpdateMe(ctx, mine.AccessToken, &domain.UpdateMeRequest{FullName: "New Name"}); err != nil {
		t.Fatal(err)
	}
	if repo.usersByEmail["me@example.com"].FullName != "New Name" || repo.usersByEmail["other@example.com"].FullName != "Old Name" {
		t.Fatal("only the caller's own name may change")
	}
	if _, err := uc.GetMe(ctx, ""); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("no token: %v", err)
	}
	if _, err := uc.GetMe(ctx, mine.RefreshToken); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("a refresh token must not read the account: %v", err)
	}
	repo.usersByEmail["other@example.com"].IsActive = false
	if _, err := uc.GetMe(ctx, other.AccessToken); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("a disabled account: %v", err)
	}
}

// The cutoff of a password change can appear AFTER Refresh checked it and BEFORE the new token is stored: the token
// that was just issued must then be refused and revoked, not handed to the holder of the old one.
func TestRefreshRacingWithSignOutEverywhereDoesNotSurvive(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	old := registerAndLogin(t, uc, "user@example.com")
	time.Sleep(3 * time.Millisecond)
	repo.onStoreRefresh = func() { // the concurrent password change lands here
		repo.validAfter[repo.usersByEmail["user@example.com"].ID] = time.Now()
		repo.onStoreRefresh = nil
	}
	pair, err := uc.Refresh(ctx, old.RefreshToken)
	if !errors.Is(err, ErrTokenRevoked) || pair != nil {
		t.Fatalf("the racing refresh must be refused: %v", err)
	}
	live := 0
	for _, rec := range repo.refreshTokens {
		if !rec.revoked {
			live++
		}
	}
	if live != 0 {
		// the login token was consumed by the rotation and the new one revoked
		t.Fatalf("no refresh token may stay usable, live = %d", live)
	}
}

func TestForgotPasswordDoesTheSameSynchronousWorkForEveryEmail(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	mail := &fakeMailer{}
	uc := NewAuthUsecase(repo, repo, testJWTConfig(), nil, mail).(*authUsecase)
	var deferred []func()
	uc.async = func(f func()) { deferred = append(deferred, f) }
	registerAndLogin(t, uc, "user@example.com")
	deferred = nil // the welcome mail scheduled by Register is not what this test is about

	if err := uc.ForgotPassword(ctx, &domain.ForgotPasswordRequest{Email: "user@example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(repo.otps) != 0 || len(mail.sentTo) != 0 {
		t.Fatal("OTP generation, storage and mail must not run on the request path")
	}
	if len(deferred) != 1 {
		t.Fatalf("an existing account schedules the detached work, got %d", len(deferred))
	}
	if err := uc.ForgotPassword(ctx, &domain.ForgotPasswordRequest{Email: "nobody@example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(deferred) != 1 {
		t.Fatal("an unknown account schedules nothing")
	}
	deferred[0]()
	if len(repo.otps) != 1 || len(mail.sentTo) != 1 {
		t.Fatalf("the detached work stores the OTP and sends the mail: %d %d", len(repo.otps), len(mail.sentTo))
	}
}

// A login that verified the OLD password while a reset landed must not leave a session behind.
func TestLoginRacingWithAPasswordResetLeavesNoSession(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	if _, err := uc.Register(ctx, &domain.RegisterRequest{Email: "user@example.com", Password: accountPassword}); err != nil {
		t.Fatal(err)
	}
	id := repo.usersByEmail["user@example.com"].ID
	repo.onStoreRefresh = func() { // the reset's password write lands while the token is being stored
		changed := *repo.usersByID[id]
		changed.PasswordHash = "new-hash"
		repo.usersByID[id] = &changed
		repo.onStoreRefresh = nil
	}
	pair, err := uc.Login(ctx, &domain.AuthRequest{Email: "user@example.com", Password: accountPassword})
	if !errors.Is(err, ErrInvalidCredentials) || pair != nil {
		t.Fatalf("a login overtaken by a password change must be refused: %v", err)
	}
	for id, rec := range repo.refreshTokens {
		if !rec.revoked {
			t.Fatalf("the token minted during the race must be revoked: %s", id)
		}
	}
}

func TestSessionCutoffIsInclusiveAndOnlyMovesForward(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	at := time.UnixMilli(2_000_000)
	_ = repo.SetTokensValidAfter(ctx, "u", at, time.Hour)
	_ = repo.SetTokensValidAfter(ctx, "u", at.Add(-time.Second), time.Hour) // a slower, older request
	if got, _ := repo.TokensValidAfter(ctx, "u"); !got.Equal(at) {
		t.Fatalf("the cutoff moved backwards: %v", got)
	}
	for ms, wantRevoked := range map[float64]bool{1_999_999: true, 2_000_000: true, 2_000_001: false} {
		got, err := uc.issuedBeforeSessionReset(ctx, map[string]any{"user_id": "u", "iat_ms": ms})
		if err != nil || got != wantRevoked {
			t.Fatalf("iat_ms=%v revoked=%v want %v (%v)", ms, got, wantRevoked, err)
		}
	}
}

// A change verified against an old read must not overwrite a reset that completed while its bcrypt was running.
func TestStaleChangePasswordCannotOverwriteAReset(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	tokens := registerAndLogin(t, uc, "user@example.com")
	user := repo.usersByEmail["user@example.com"]
	repo.otps["user@example.com"] = hashOTP(testJWTConfig().Secret, "user@example.com", "123456")
	repo.onStoreRefresh = nil
	// the victim's reset completes between the stale change's verification and its write: simulate by resetting
	// right before the change reaches the database write
	resetDone := false
	repo.beforeUpdatePassword = func() {
		if resetDone {
			return
		}
		resetDone = true
		user.PasswordHash = "hash-from-the-victims-reset"
	}
	_, err := uc.ChangePassword(ctx, tokens.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: accountPassword, NewPassword: "Attacker-password-1"})
	if !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("the stale change must be refused: %v", err)
	}
	if user.PasswordHash != "hash-from-the-victims-reset" {
		t.Fatal("the victim's reset was overwritten")
	}
}
