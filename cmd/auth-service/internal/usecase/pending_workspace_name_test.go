package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

var errPendingNameStore = errors.New("redis down")

func (r *fakeAuthRepo) StorePendingWorkspaceName(_ context.Context, userID, name string, _ time.Duration) error {
	if r.pendingNameErr != nil {
		return r.pendingNameErr
	}
	if r.pendingNames == nil {
		r.pendingNames = map[string]string{}
	}
	r.pendingNames[userID] = name
	return nil
}

func (r *fakeAuthRepo) PendingWorkspaceName(_ context.Context, userID string) (string, error) {
	if r.pendingNameErr != nil {
		return "", r.pendingNameErr
	}
	return r.pendingNames[userID], nil
}

func registerWithName(t *testing.T, repo *fakeAuthRepo, email, name string) *domain.User {
	t.Helper()
	user, err := newTestAuthUsecase(repo).Register(context.Background(), &domain.RegisterRequest{
		Email: email, Password: "secret", WorkspaceName: name,
	})
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	return user
}

func TestRegisterKeepsTrimmedPendingWorkspaceName(t *testing.T) {
	repo := newFakeAuthRepo()
	user := registerWithName(t, repo, "ws@example.com", "  Cửa hàng Hoa Mai  ")
	if got := repo.pendingNames[user.ID]; got != "Cửa hàng Hoa Mai" {
		t.Fatalf("stored name = %q", got)
	}
}

func TestRegisterDropsTooLongOrMissingWorkspaceName(t *testing.T) {
	for name, input := range map[string]string{"missing": "", "blank": "   ", "too long": strings.Repeat("a", 121)} {
		repo := newFakeAuthRepo()
		user := registerWithName(t, repo, "x@example.com", input)
		if got, ok := repo.pendingNames[user.ID]; ok || got != "" {
			t.Fatalf("%s: stored %q, want nothing", name, got)
		}
	}
	repo := newFakeAuthRepo() // exactly 120 multi-byte runes is accepted
	user := registerWithName(t, repo, "edge@example.com", strings.Repeat("ế", 120))
	if repo.pendingNames[user.ID] == "" {
		t.Fatal("120 runes should be kept")
	}
}

func TestMeReturnsOnlyTheCallersPendingWorkspaceName(t *testing.T) {
	ctx := context.Background()
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	mine := registerAndLogin(t, uc, "me@example.com")
	other := registerAndLogin(t, uc, "other@example.com")
	repo.pendingNames = map[string]string{repo.usersByEmail["me@example.com"].ID: "Cửa hàng Hoa Mai"}

	if me, err := uc.GetMe(ctx, mine.AccessToken); err != nil || me.PendingWorkspaceName != "Cửa hàng Hoa Mai" {
		t.Fatalf("GetMe() = %+v, %v", me, err)
	}
	if me, err := uc.GetMe(ctx, other.AccessToken); err != nil || me.PendingWorkspaceName != "" {
		t.Fatalf("another account must not see it: %+v, %v", me, err)
	}
	repo.pendingNameErr = errPendingNameStore // an outage must not break /me
	if me, err := uc.GetMe(ctx, mine.AccessToken); err != nil || me.Email != "me@example.com" || me.PendingWorkspaceName != "" {
		t.Fatalf("/me must survive a name-store outage: %+v, %v", me, err)
	}
}

func TestRegisterSucceedsWhenPendingNameStoreFails(t *testing.T) {
	repo := newFakeAuthRepo()
	repo.pendingNameErr = errPendingNameStore
	if user := registerWithName(t, repo, "down@example.com", "Cửa hàng"); user.ID == "" {
		t.Fatal("registration must not depend on the optional name store")
	}
}
