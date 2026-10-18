package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func TestRegisterSendsTheWelcomeMailAndAMailFailureNeverBlocksIt(t *testing.T) {
	repo := newFakeAuthRepo()
	mail := &fakeMailer{}
	uc := newSyncUsecase(repo, mail)
	if _, err := uc.Register(context.Background(), &domain.RegisterRequest{Email: "new@example.com", Password: accountPassword, FullName: "Nguyễn <b>An</b>"}); err != nil {
		t.Fatal(err)
	}
	if len(mail.sentTo) != 1 || mail.sentTo[0] != "new@example.com" || mail.subject != "[Livento] Chào mừng bạn đến với Livento" {
		t.Fatalf("welcome mail: to=%v subject=%q", mail.sentTo, mail.subject)
	}
	if strings.Contains(mail.body, "<b>An</b>") || !strings.Contains(mail.body, "&lt;b&gt;An&lt;/b&gt;") {
		t.Fatalf("the name reaches the HTML escaped, never as markup:\n%s", mail.body)
	}

	failing := &fakeMailer{err: errors.New("smtp down")}
	uc = newSyncUsecase(newFakeAuthRepo(), failing)
	if _, err := uc.Register(context.Background(), &domain.RegisterRequest{Email: "other@example.com", Password: accountPassword, FullName: "B"}); err != nil {
		t.Fatalf("a mail failure must never fail the registration: %v", err)
	}
}

func TestChangePasswordSendsASecurityNoticeWithoutAnySecret(t *testing.T) {
	repo := newFakeAuthRepo()
	mail := &fakeMailer{}
	uc := newSyncUsecase(repo, mail)
	tokens := registerAndLogin(t, uc, "owner@example.com")
	if _, err := uc.ChangePassword(context.Background(), tokens.AccessToken, &domain.ChangePasswordRequest{CurrentPassword: accountPassword, NewPassword: "A-brand-new-password-9"}); err != nil {
		t.Fatal(err)
	}
	if mail.subject != "[Livento] Mật khẩu của bạn đã được thay đổi" || len(mail.sentTo) != 1 || mail.sentTo[0] != "owner@example.com" {
		t.Fatalf("security notice: to=%v subject=%q", mail.sentTo, mail.subject)
	}
	for _, secret := range []string{accountPassword, "A-brand-new-password-9"} {
		if strings.Contains(mail.body, secret) {
			t.Fatalf("the notice must never carry a password")
		}
	}
	if !strings.Contains(mail.body, "/quen-mat-khau") {
		t.Fatal("the notice links to the password reset page")
	}
}

func TestResetOTPMailKeepsTheCodeOutOfTheSubject(t *testing.T) {
	repo := newFakeAuthRepo()
	mail := &fakeMailer{}
	uc := newSyncUsecase(repo, mail)
	uc.sendResetOTP("user@example.com", "482913")
	if strings.Contains(mail.subject, "482913") || !strings.Contains(mail.body, "482913") {
		t.Fatalf("the code belongs in the body only: subject=%q", mail.subject)
	}
}
