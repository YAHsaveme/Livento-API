package usecase

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"golang.org/x/oauth2"
)

type verifyingSecurity struct {
	reviewSecurity
	repo *fakeAuthRepo
}

func (s *verifyingSecurity) VerifyGoogleEmail(_ context.Context, userID, email string) error {
	now := time.Now().UTC()
	s.repo.usersByEmail[email].EmailVerifiedAt = &now
	return nil
}

// A reset OTP proves mailbox ownership: afterwards Google sign-in works, and the
// attacker's pre-registration password no longer exists.
func TestResetVerifiesEmailSoGoogleLoginWorks(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	registerAndLogin(t, uc, "victim@example.test")
	uc.security = &verifyingSecurity{repo: repo}
	repo.otps["victim@example.test"] = hashOTP(testJWTConfig().Secret, "victim@example.test", "123456")
	if err := uc.ResetPassword(t.Context(), &domain.ResetPasswordRequest{Email: "victim@example.test", OTP: "123456", NewPassword: "Owner-password-456"}); err != nil {
		t.Fatal(err)
	}
	if repo.usersByEmail["victim@example.test"].EmailVerifiedAt == nil {
		t.Fatal("reset did not verify the email")
	}
	uc.oauthCfg = &oauth2.Config{ClientID: "fixture", Endpoint: oauth2.Endpoint{TokenURL: "https://oauth.invalid/token"}}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: googleTransport{}})
	if pair, err := uc.GoogleLogin(ctx, "code"); err != nil || pair == nil {
		t.Fatalf("google login after reset: %v", err)
	}
}
