package repository

import (
	"context"
	"testing"
	"time"
)

func TestPendingWorkspaceNameExpiresAndIsPerUser(t *testing.T) {
	ctx := context.Background()
	repo, server := newOTPRepo(t)
	if name, err := repo.PendingWorkspaceName(ctx, "u1"); err != nil || name != "" {
		t.Fatalf("none stored must read empty: %q %v", name, err)
	}
	if err := repo.StorePendingWorkspaceName(ctx, "u1", "Cửa hàng Hoa Mai", 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if name, err := repo.PendingWorkspaceName(ctx, "u1"); err != nil || name != "Cửa hàng Hoa Mai" {
		t.Fatalf("round trip: %q %v", name, err)
	}
	if name, _ := repo.PendingWorkspaceName(ctx, "u2"); name != "" {
		t.Fatalf("another user must not see it: %q", name)
	}
	server.FastForward(31 * 24 * time.Hour)
	if name, err := repo.PendingWorkspaceName(ctx, "u1"); err != nil || name != "" {
		t.Fatalf("must expire: %q %v", name, err)
	}
}
