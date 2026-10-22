package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

// A disabled account must lose workspace authority even while still a member row.
func TestDisabledUserLosesTenantAuthority(t *testing.T) {
	ctx := context.Background()
	repo, uc, tenantID := tenantFixture(t)
	repo.members[tenantID]["admin-1"] = &domain.TenantMember{TenantID: tenantID, UserID: "admin-1", Role: domain.RoleAdmin, IsActive: true}
	if _, err := uc.UpdateProfile(ctx, "admin-1", tenantID, validProfile()); err != nil {
		t.Fatalf("active admin: %v", err)
	}
	repo.members[tenantID]["admin-1"].IsActive = false
	if _, err := uc.UpdateProfile(ctx, "admin-1", tenantID, validProfile()); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("disabled admin write: %v", err)
	}
	if _, err := uc.GetProfile(ctx, "admin-1", tenantID); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("disabled admin read: %v", err)
	}
	if err := uc.CheckPermission(ctx, "admin-1", tenantID, "stream:read"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("disabled admin permission: %v", err)
	}
}
