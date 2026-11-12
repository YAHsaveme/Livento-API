package usecase

import (
	"context"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func TestRegisterKeepsTrimmedPendingWorkspaceName(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	user, err := uc.Register(context.Background(), &domain.RegisterRequest{
		Email: "ws@example.com", Password: "secret", WorkspaceName: "  Cửa hàng Hoa Mai  ",
	})
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if user.PendingWorkspaceName != "Cửa hàng Hoa Mai" {
		t.Fatalf("pending workspace name = %q", user.PendingWorkspaceName)
	}
	if got := meOf(repo.usersByEmail["ws@example.com"]).PendingWorkspaceName; got != "Cửa hàng Hoa Mai" {
		t.Fatalf("/me pending workspace name = %q", got)
	}
}

func TestRegisterDropsTooLongOrMissingWorkspaceName(t *testing.T) {
	for name, input := range map[string]string{"missing": "", "blank": "   ", "too long": strings.Repeat("a", 121)} {
		repo := newFakeAuthRepo()
		uc := newTestAuthUsecase(repo)
		user, err := uc.Register(context.Background(), &domain.RegisterRequest{
			Email: "x@example.com", Password: "secret", WorkspaceName: input,
		})
		if err != nil {
			t.Fatalf("%s: Register() error = %v", name, err)
		}
		if user.PendingWorkspaceName != "" {
			t.Fatalf("%s: pending workspace name = %q, want empty", name, user.PendingWorkspaceName)
		}
	}
	// exactly 120 multi-byte runes is still accepted
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	user, err := uc.Register(context.Background(), &domain.RegisterRequest{
		Email: "edge@example.com", Password: "secret", WorkspaceName: strings.Repeat("ế", 120),
	})
	if err != nil || user.PendingWorkspaceName == "" {
		t.Fatalf("120 runes should be kept: %v %q", err, user.PendingWorkspaceName)
	}
}
