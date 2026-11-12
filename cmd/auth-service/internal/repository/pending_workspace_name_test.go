package repository

import (
	"testing"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func TestPendingWorkspaceNameRoundTrip(t *testing.T) {
	r, plain := completionRepo(t) // user created without a workspace name
	ctx := t.Context()
	got, err := r.GetUserByID(ctx, plain.ID)
	if err != nil || got == nil || got.PendingWorkspaceName != "" {
		t.Fatalf("empty name should read back empty: %v %#v", err, got)
	}
	named := &domain.User{Email: uuid.NewString() + "@invalid.test", PasswordHash: "x", LegalVersion: "2026-10-21", PendingWorkspaceName: "Cửa hàng Hoa Mai"}
	if err = r.CreateUser(ctx, named); err != nil {
		t.Fatal(err)
	}
	for name, load := range map[string]func() (*domain.User, error){
		"id":    func() (*domain.User, error) { return r.GetUserByID(ctx, named.ID) },
		"email": func() (*domain.User, error) { return r.GetUserByEmail(ctx, named.Email) },
	} {
		u, err := load()
		if err != nil || u == nil || u.PendingWorkspaceName != "Cửa hàng Hoa Mai" {
			t.Fatalf("%s: %v %#v", name, err, u)
		}
	}
}
