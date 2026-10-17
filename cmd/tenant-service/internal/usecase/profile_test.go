package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

func validProfile() *domain.UpdateProfileRequest {
	return &domain.UpdateProfileRequest{
		LegalName: "Công ty TNHH Livento", TaxID: "0312345678", Phone: "0901 234 567",
		Address: "1 Lê Lợi, Quận 1, TP.HCM", ContactEmail: "Lien.He@Example.com",
	}
}

func TestProfileValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*domain.UpdateProfileRequest)
		ok     bool
	}{
		{"valid", func(*domain.UpdateProfileRequest) {}, true},
		{"empty clears everything", func(r *domain.UpdateProfileRequest) { *r = domain.UpdateProfileRequest{} }, true},
		{"tax id with branch suffix", func(r *domain.UpdateProfileRequest) { r.TaxID = "0312345678-001" }, true},
		{"tax id too short", func(r *domain.UpdateProfileRequest) { r.TaxID = "12345" }, false},
		{"tax id letters", func(r *domain.UpdateProfileRequest) { r.TaxID = "03123456AB" }, false},
		{"phone +84", func(r *domain.UpdateProfileRequest) { r.Phone = "+84 901.234.567" }, true},
		{"phone not vietnamese", func(r *domain.UpdateProfileRequest) { r.Phone = "12345" }, false},
		{"email bad", func(r *domain.UpdateProfileRequest) { r.ContactEmail = "not-an-email" }, false},
		{"email with display name", func(r *domain.UpdateProfileRequest) { r.ContactEmail = "X <x@example.com>" }, false},
		{"name too long", func(r *domain.UpdateProfileRequest) { r.LegalName = strings.Repeat("a", 201) }, false},
		{"address too long", func(r *domain.UpdateProfileRequest) { r.Address = strings.Repeat("a", 501) }, false},
		{"control char in name", func(r *domain.UpdateProfileRequest) { r.LegalName = "a\x00b" }, false},
	}
	for _, tc := range cases {
		req := validProfile()
		tc.mutate(req)
		got, err := normalizeProfile(req)
		if tc.ok && err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("%s: want ErrInvalidProfile, got %v", tc.name, err)
		}
		if tc.name == "valid" && (got.Phone != "0901234567" || got.ContactEmail != "lien.he@example.com") {
			t.Fatalf("not canonicalized: %+v", got)
		}
	}
}

func TestProfileAccessFollowsRoles(t *testing.T) {
	ctx := context.Background()
	repo, uc, tenantID := tenantFixture(t)
	repo.members[tenantID]["viewer-1"] = &domain.TenantMember{TenantID: tenantID, UserID: "viewer-1", Role: domain.RoleViewer, IsActive: true}
	repo.members[tenantID]["admin-1"] = &domain.TenantMember{TenantID: tenantID, UserID: "admin-1", Role: domain.RoleAdmin, IsActive: true}

	if _, err := uc.UpdateProfile(ctx, "stranger", tenantID, validProfile()); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger must not write: %v", err)
	}
	if _, err := uc.UpdateProfile(ctx, "viewer-1", tenantID, validProfile()); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("viewer must not write: %v", err)
	}
	if _, err := uc.UpdateProfile(ctx, "admin-1", tenantID, validProfile()); err != nil {
		t.Fatalf("admin writes: %v", err)
	}
	if got, err := uc.GetProfile(ctx, "viewer-1", tenantID); err != nil || got.LegalName == "" {
		t.Fatalf("any member reads: %+v %v", got, err)
	}
	if _, err := uc.GetProfile(ctx, "stranger", tenantID); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger must not read: %v", err)
	}

	created, err := uc.CreateWorkspace(ctx, "owner-2", &domain.CreateWorkspaceRequest{Name: "B", Slug: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := uc.GetProfile(ctx, "owner-2", created.ID); err != nil || got.LegalName != "" {
		t.Fatalf("a never-saved profile reads as empty: %+v %v", got, err)
	}
}

func TestAuditTrailCoversTenantChangesAtomically(t *testing.T) {
	ctx := context.Background()
	repo, uc, tenantID := tenantFixture(t)
	repo.members[tenantID]["viewer-1"] = &domain.TenantMember{TenantID: tenantID, UserID: "viewer-1", Role: domain.RoleViewer, IsActive: true}

	if _, err := uc.UpdateWorkspace(ctx, "owner-1", tenantID, &domain.UpdateWorkspaceRequest{Name: "Studio"}); err != nil {
		t.Fatal(err)
	}
	if len(repo.audits) != 0 {
		t.Fatal("renaming to the same name changes nothing and writes no event")
	}
	if _, err := uc.UpdateWorkspace(ctx, "owner-1", tenantID, &domain.UpdateWorkspaceRequest{Name: "Studio 2"}); err != nil {
		t.Fatal(err)
	}
	if len(repo.audits) != 1 || repo.audits[0].Action != "workspace.rename" || repo.audits[0].ChangedFields[0] != "name" || repo.audits[0].ActorUserID != "owner-1" {
		t.Fatalf("rename event: %+v", repo.audits)
	}
	if err := uc.RemoveMember(ctx, "owner-1", tenantID, "viewer-1"); err != nil {
		t.Fatal(err)
	}
	if last := repo.audits[len(repo.audits)-1]; last.Action != "member.remove" || last.TargetID != "viewer-1" {
		t.Fatalf("remove event: %+v", last)
	}

	// the change and its event are one unit: a failing audit store fails the change
	repo.auditErr = errors.New("db down")
	if _, err := uc.UpdateWorkspace(ctx, "owner-1", tenantID, &domain.UpdateWorkspaceRequest{Name: "Studio 3"}); err == nil {
		t.Fatal("a change whose audit event cannot be written must not succeed")
	}
	repo.auditErr = nil

	events, err := uc.ListAuditEvents(ctx, "owner-1", tenantID, 0, "")
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %d, %v", len(events), err)
	}
	if _, err := uc.ListAuditEvents(ctx, "stranger", tenantID, 10, ""); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("only owner/admin read the trail: %v", err)
	}
	if _, err := uc.ListAuditEvents(ctx, "owner-1", tenantID, 10, "not-a-uuid"); err == nil {
		t.Fatal("a malformed cursor is refused")
	}
}
