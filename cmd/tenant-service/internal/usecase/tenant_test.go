package usecase

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

type fakeTenantRepo struct {
	tenants     map[string]*domain.Tenant
	members     map[string]map[string]*domain.TenantMember
	users       map[string]*domain.DirectoryUser
	invitations map[string]*domain.WorkspaceInvitation
	profiles    map[string]*domain.TenantProfile
	audits      []*domain.AuditEvent
	auditErr    error

	createTenantErr     error
	getTenantErr        error
	getTenantsByUserErr error
	updateTenantErr     error
	deleteTenantErr     error
	addMemberErr        error
	getMemberErr        error
	getMembersErr       error
	updateRoleErr       error
	removeMemberErr     error
}

type fakeInvitationNotifier struct {
	delivery domain.InvitationDelivery
	err      error
}

func (n *fakeInvitationNotifier) SendWorkspaceInvitation(_ context.Context, delivery domain.InvitationDelivery) error {
	n.delivery = delivery
	return n.err
}

func newFakeTenantRepo() *fakeTenantRepo {
	return &fakeTenantRepo{
		tenants:     make(map[string]*domain.Tenant),
		members:     make(map[string]map[string]*domain.TenantMember),
		users:       make(map[string]*domain.DirectoryUser),
		invitations: make(map[string]*domain.WorkspaceInvitation),
		profiles:    make(map[string]*domain.TenantProfile),
	}
}

func (r *fakeTenantRepo) GetProfile(_ context.Context, tenantID string) (*domain.TenantProfile, error) {
	return r.profiles[tenantID], nil
}

func (r *fakeTenantRepo) SaveProfileAudited(_ context.Context, p *domain.TenantProfile) (*domain.TenantProfile, error) {
	r.profiles[p.TenantID] = p
	r.audits = append(r.audits, &domain.AuditEvent{TenantID: p.TenantID, ActorUserID: p.UpdatedBy, Action: "profile.update"})
	return p, nil
}

func (r *fakeTenantRepo) RecordAudit(_ context.Context, e *domain.AuditEvent) error {
	if r.auditErr != nil {
		return r.auditErr
	}
	r.audits = append(r.audits, e)
	return nil
}

func (r *fakeTenantRepo) ListAuditEvents(_ context.Context, tenantID string, limit int, _ string) ([]*domain.AuditEvent, error) {
	out := []*domain.AuditEvent{}
	for _, e := range r.audits {
		if e.TenantID == tenantID && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (r *fakeTenantRepo) CreateTenant(_ context.Context, tenant *domain.Tenant) error {
	if r.createTenantErr != nil {
		return r.createTenantErr
	}
	r.tenants[tenant.ID] = tenant
	return nil
}

func (r *fakeTenantRepo) CreateTenantWithOwner(_ context.Context, tenant *domain.Tenant, owner *domain.TenantMember) error {
	if r.createTenantErr != nil {
		return r.createTenantErr
	}
	if r.addMemberErr != nil {
		return r.addMemberErr
	}
	r.tenants[tenant.ID] = tenant
	if owner.ID == "" {
		owner.ID = "member-" + owner.UserID
	}
	owner.IsActive = true
	if r.members[owner.TenantID] == nil {
		r.members[owner.TenantID] = make(map[string]*domain.TenantMember)
	}
	r.members[owner.TenantID][owner.UserID] = owner
	return nil
}

func (r *fakeTenantRepo) GetTenantByID(_ context.Context, id string) (*domain.Tenant, error) {
	if r.getTenantErr != nil {
		return nil, r.getTenantErr
	}
	return r.tenants[id], nil
}

func (r *fakeTenantRepo) GetTenantsByUserID(_ context.Context, userID string) ([]*domain.Tenant, error) {
	if r.getTenantsByUserErr != nil {
		return nil, r.getTenantsByUserErr
	}
	var tenants []*domain.Tenant
	for tenantID, members := range r.members {
		if _, ok := members[userID]; ok {
			tenants = append(tenants, r.tenants[tenantID])
		}
	}
	return tenants, nil
}

func (r *fakeTenantRepo) UpdateTenant(ctx context.Context, tenant *domain.Tenant) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	if r.updateTenantErr != nil {
		return r.updateTenantErr
	}
	r.tenants[tenant.ID] = tenant
	return nil
}

func (r *fakeTenantRepo) DeleteTenant(_ context.Context, id string) error {
	if r.deleteTenantErr != nil {
		return r.deleteTenantErr
	}
	delete(r.tenants, id)
	delete(r.members, id)
	return nil
}

func (r *fakeTenantRepo) AddMember(ctx context.Context, member *domain.TenantMember) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	if r.addMemberErr != nil {
		return r.addMemberErr
	}
	if member.ID == "" {
		member.ID = "member-" + member.UserID
	}
	member.IsActive = true
	if r.members[member.TenantID] == nil {
		r.members[member.TenantID] = make(map[string]*domain.TenantMember)
	}
	r.members[member.TenantID][member.UserID] = member
	return nil
}

func (r *fakeTenantRepo) GetMember(_ context.Context, tenantID, userID string) (*domain.TenantMember, error) {
	if r.getMemberErr != nil {
		return nil, r.getMemberErr
	}
	if r.members[tenantID] == nil {
		return nil, nil
	}
	return r.members[tenantID][userID], nil
}

func (r *fakeTenantRepo) GetMembers(_ context.Context, tenantID string) ([]*domain.TenantMember, error) {
	if r.getMembersErr != nil {
		return nil, r.getMembersErr
	}
	var members []*domain.TenantMember
	for _, member := range r.members[tenantID] {
		members = append(members, member)
	}
	return members, nil
}

func (r *fakeTenantRepo) UpdateMemberRole(ctx context.Context, tenantID, userID, role string) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	if r.updateRoleErr != nil {
		return r.updateRoleErr
	}
	r.members[tenantID][userID].Role = role
	return nil
}

func (r *fakeTenantRepo) RemoveMember(ctx context.Context, tenantID, userID string) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	if r.removeMemberErr != nil {
		return r.removeMemberErr
	}
	delete(r.members[tenantID], userID)
	return nil
}

func (r *fakeTenantRepo) GetUserByEmail(_ context.Context, email string) (*domain.DirectoryUser, error) {
	return r.users[email], nil
}

func (r *fakeTenantRepo) CreateInvitation(ctx context.Context, invitation *domain.WorkspaceInvitation) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	for _, existing := range r.invitations {
		if existing.TenantID == invitation.TenantID && existing.Email == invitation.Email && existing.Status == "pending" {
			return errors.New("duplicate 23505")
		}
	}
	r.invitations[invitation.ID] = invitation
	return nil
}

func (r *fakeTenantRepo) ListInvitations(_ context.Context, tenantID string) ([]*domain.WorkspaceInvitation, error) {
	result := make([]*domain.WorkspaceInvitation, 0)
	for _, invitation := range r.invitations {
		if invitation.TenantID == tenantID && invitation.Status == "pending" {
			result = append(result, invitation)
		}
	}
	return result, nil
}

func (r *fakeTenantRepo) RevokeInvitation(ctx context.Context, tenantID, invitationID string) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	if invitation := r.invitations[invitationID]; invitation != nil && invitation.TenantID == tenantID {
		invitation.Status = "revoked"
	}
	return nil
}

func (r *fakeTenantRepo) AcceptInvitation(ctx context.Context, tokenHash []byte, email, userID string, now time.Time) (*domain.TenantMember, error) {
	if err := r.ctxAudit(ctx); err != nil {
		return nil, err
	}
	for _, invitation := range r.invitations {
		if bytes.Equal(invitation.TokenHash, tokenHash) && invitation.Email == email && invitation.Status == "pending" && invitation.ExpiresAt.After(now) {
			member := &domain.TenantMember{ID: "member-" + userID, TenantID: invitation.TenantID, UserID: userID, Email: email, Role: invitation.Role, IsActive: true, JoinedAt: now}
			if r.members[invitation.TenantID] == nil {
				r.members[invitation.TenantID] = make(map[string]*domain.TenantMember)
			}
			r.members[invitation.TenantID][userID] = member
			invitation.Status = "accepted"
			return member, nil
		}
	}
	return nil, nil
}

func (r *fakeTenantRepo) TransferOwnership(ctx context.Context, tenantID, currentOwnerID, targetUserID string) error {
	if err := r.ctxAudit(ctx); err != nil {
		return err
	}
	r.members[tenantID][currentOwnerID].Role = domain.RoleAdmin
	r.members[tenantID][targetUserID].Role = domain.RoleOwner
	return nil
}

func TestCreateWorkspaceCreatesTenantAndOwnerMembership(t *testing.T) {
	repo := newFakeTenantRepo()
	uc := NewTenantUsecase(repo)

	tenant, err := uc.CreateWorkspace(context.Background(), "owner-1", &domain.CreateWorkspaceRequest{
		Name: "Studio",
		Slug: "studio",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace() error = %v", err)
	}
	if _, err := uuid.Parse(tenant.ID); err != nil {
		t.Fatalf("tenant ID is not UUID: %q", tenant.ID)
	}
	if tenant.CreatedBy != "owner-1" || tenant.Name != "Studio" || tenant.Slug != "studio" {
		t.Fatalf("tenant = %#v", tenant)
	}
	if len(tenant.Config) != 0 {
		t.Fatalf("tenant config = %#v, want no unapproved commercial defaults", tenant.Config)
	}
	member := repo.members[tenant.ID]["owner-1"]
	if member == nil || member.Role != domain.RoleOwner {
		t.Fatalf("owner membership = %#v", member)
	}
}

func TestCreateWorkspaceReplayReturnsTheWorkspaceAlreadyCreatedByTheSameUser(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantRepo()
	uc := NewTenantUsecase(repo)
	req := &domain.CreateWorkspaceRequest{Name: "Studio", Slug: "studio-a1b2c3"}
	first, err := uc.CreateWorkspace(ctx, "owner-1", req)
	if err != nil {
		t.Fatalf("first CreateWorkspace() error = %v", err)
	}

	// The database refuses the replayed slug (SQLSTATE 23505): the same user gets the workspace back.
	repo.createTenantErr = errors.New(`ERROR: duplicate key value violates unique constraint "tenants_slug_key" (SQLSTATE 23505)`)
	again, err := uc.CreateWorkspace(ctx, "owner-1", req)
	if err != nil || again == nil || again.ID != first.ID {
		t.Fatalf("replay CreateWorkspace() = %#v, %v; want the first workspace %s", again, err, first.ID)
	}

	// Another user must never receive a workspace they do not own just because the slug collides.
	other, err := uc.CreateWorkspace(ctx, "owner-2", req)
	if other != nil || err == nil {
		t.Fatalf("other user CreateWorkspace() = %#v, %v; want the duplicate error", other, err)
	}
}

func TestCreateWorkspaceReturnsRepositoryErrors(t *testing.T) {
	createErr := errors.New("create failed")
	repo := newFakeTenantRepo()
	repo.createTenantErr = createErr
	uc := NewTenantUsecase(repo)

	tenant, err := uc.CreateWorkspace(context.Background(), "owner-1", &domain.CreateWorkspaceRequest{Name: "A", Slug: "a"})
	if !errors.Is(err, createErr) || tenant != nil {
		t.Fatalf("CreateWorkspace() tenant=%#v error=%v", tenant, err)
	}

	addMemberErr := errors.New("member failed")
	repo = newFakeTenantRepo()
	repo.addMemberErr = addMemberErr
	uc = NewTenantUsecase(repo)

	tenant, err = uc.CreateWorkspace(context.Background(), "owner-1", &domain.CreateWorkspaceRequest{Name: "A", Slug: "a"})
	if !errors.Is(err, addMemberErr) || tenant != nil {
		t.Fatalf("CreateWorkspace() tenant=%#v error=%v", tenant, err)
	}
}

func TestGetWorkspaceRequiresMembershipAndTenantExists(t *testing.T) {
	repo, uc, tenantID := tenantFixture(t)

	tenant, err := uc.GetWorkspace(context.Background(), "owner-1", tenantID)
	if err != nil {
		t.Fatalf("GetWorkspace() error = %v", err)
	}
	if tenant.ID != tenantID {
		t.Fatalf("tenant ID = %q, want %q", tenant.ID, tenantID)
	}

	_, err = uc.GetWorkspace(context.Background(), "stranger", tenantID)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("GetWorkspace() stranger error = %v, want ErrPermissionDenied", err)
	}

	delete(repo.tenants, tenantID)
	_, err = uc.GetWorkspace(context.Background(), "owner-1", tenantID)
	if !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("GetWorkspace() missing tenant error = %v, want ErrTenantNotFound", err)
	}
}

func TestUpdateWorkspaceAllowsOwnerAndAdminOnly(t *testing.T) {
	_, uc, tenantID := tenantFixture(t)
	_, err := uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "admin-1", Role: domain.RoleAdmin})
	if err != nil {
		t.Fatalf("InviteMember(admin) error = %v", err)
	}
	_, err = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "member-1", Role: domain.RoleMember})
	if err != nil {
		t.Fatalf("InviteMember(member) error = %v", err)
	}

	updated, err := uc.UpdateWorkspace(context.Background(), "admin-1", tenantID, &domain.UpdateWorkspaceRequest{Name: "Updated"})
	if err != nil {
		t.Fatalf("UpdateWorkspace() admin error = %v", err)
	}
	if updated.Name != "Updated" || updated.Slug != "studio" {
		t.Fatalf("updated tenant = %#v", updated)
	}

	_, err = uc.UpdateWorkspace(context.Background(), "member-1", tenantID, &domain.UpdateWorkspaceRequest{Name: "Denied"})
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("UpdateWorkspace() member error = %v, want ErrPermissionDenied", err)
	}
}

func TestDeleteWorkspaceOwnerOnly(t *testing.T) {
	repo, uc, tenantID := tenantFixture(t)
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "admin-1", Role: domain.RoleAdmin})

	err := uc.DeleteWorkspace(context.Background(), "admin-1", tenantID)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("DeleteWorkspace() admin error = %v, want ErrPermissionDenied", err)
	}

	err = uc.DeleteWorkspace(context.Background(), "owner-1", tenantID)
	if err != nil {
		t.Fatalf("DeleteWorkspace() owner error = %v", err)
	}
	if repo.tenants[tenantID] != nil {
		t.Fatal("tenant should be deleted")
	}
}

func TestInviteMemberValidatesRolePermissionAndDuplicates(t *testing.T) {
	_, uc, tenantID := tenantFixture(t)

	if _, err := uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "user-2", Role: "superuser"}); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("InviteMember() invalid role error = %v, want ErrInvalidRole", err)
	}

	member, err := uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "user-2", Role: domain.RoleMember})
	if err != nil {
		t.Fatalf("InviteMember() error = %v", err)
	}
	if member.Role != domain.RoleMember {
		t.Fatalf("member = %#v", member)
	}

	if _, err := uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "user-2", Role: domain.RoleMember}); !errors.Is(err, ErrMemberExists) {
		t.Fatalf("InviteMember() duplicate error = %v, want ErrMemberExists", err)
	}

	if _, err := uc.InviteMember(context.Background(), "user-2", tenantID, &domain.InviteMemberRequest{UserID: "user-3", Role: domain.RoleMember}); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("InviteMember() member inviter error = %v, want ErrPermissionDenied", err)
	}
}

func TestListMembersRequiresMembership(t *testing.T) {
	_, uc, tenantID := tenantFixture(t)

	members, err := uc.ListMembers(context.Background(), "owner-1", tenantID)
	if err != nil {
		t.Fatalf("ListMembers() error = %v", err)
	}
	if len(members) != 1 {
		t.Fatalf("members length = %d, want 1", len(members))
	}

	_, err = uc.ListMembers(context.Background(), "stranger", tenantID)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("ListMembers() stranger error = %v, want ErrPermissionDenied", err)
	}
}

func TestUpdateMemberRoleOwnerOnly(t *testing.T) {
	repo, uc, tenantID := tenantFixture(t)
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "admin-1", Role: domain.RoleAdmin})
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "member-1", Role: domain.RoleMember})

	if err := uc.UpdateMemberRole(context.Background(), "owner-1", tenantID, "member-1", &domain.UpdateMemberRoleRequest{Role: "superuser"}); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("UpdateMemberRole() invalid role error = %v, want ErrInvalidRole", err)
	}

	if err := uc.UpdateMemberRole(context.Background(), "admin-1", tenantID, "member-1", &domain.UpdateMemberRoleRequest{Role: domain.RoleAdmin}); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("UpdateMemberRole() admin actor error = %v, want ErrPermissionDenied", err)
	}

	if err := uc.UpdateMemberRole(context.Background(), "owner-1", tenantID, "missing-user", &domain.UpdateMemberRoleRequest{Role: domain.RoleAdmin}); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("UpdateMemberRole() missing target error = %v, want ErrTenantNotFound", err)
	}

	if err := uc.UpdateMemberRole(context.Background(), "owner-1", tenantID, "member-1", &domain.UpdateMemberRoleRequest{Role: domain.RoleAdmin}); err != nil {
		t.Fatalf("UpdateMemberRole() error = %v", err)
	}
	if repo.members[tenantID]["member-1"].Role != domain.RoleAdmin {
		t.Fatalf("member role = %q, want admin", repo.members[tenantID]["member-1"].Role)
	}
}

func TestRemoveMemberAllowsOwnerOrAdminButNotOwnerTarget(t *testing.T) {
	repo, uc, tenantID := tenantFixture(t)
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "admin-1", Role: domain.RoleAdmin})
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "member-1", Role: domain.RoleMember})

	if err := uc.RemoveMember(context.Background(), "member-1", tenantID, "admin-1"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("RemoveMember() member actor error = %v, want ErrPermissionDenied", err)
	}

	if err := uc.RemoveMember(context.Background(), "admin-1", tenantID, "owner-1"); !errors.Is(err, ErrCannotRemoveOwner) {
		t.Fatalf("RemoveMember() owner target error = %v, want ErrCannotRemoveOwner", err)
	}

	if err := uc.RemoveMember(context.Background(), "admin-1", tenantID, "missing-user"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("RemoveMember() missing target error = %v, want ErrTenantNotFound", err)
	}

	if err := uc.RemoveMember(context.Background(), "admin-1", tenantID, "member-1"); err != nil {
		t.Fatalf("RemoveMember() error = %v", err)
	}
	if repo.members[tenantID]["member-1"] != nil {
		t.Fatal("member should be removed")
	}
}

func TestWorkspaceInvitationLifecycle(t *testing.T) {
	const (
		ownerID = "65f061ae-6d86-4f3e-92a2-2ee137c168eb"
		userID  = "08b7daf5-21fd-4fdb-885b-97c9f6775b75"
	)
	repo := newFakeTenantRepo()
	notifier := &fakeInvitationNotifier{}
	uc := NewTenantUsecase(repo, WithInvitationNotifier(notifier), WithPublicWebURL("http://localhost:5173"))
	tenant, err := uc.CreateWorkspace(context.Background(), ownerID, &domain.CreateWorkspaceRequest{Name: "Studio", Slug: "studio"})
	if err != nil {
		t.Fatalf("CreateWorkspace() error = %v", err)
	}

	invitation, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "member@example.com", Role: domain.RoleMember})
	if err != nil {
		t.Fatalf("CreateInvitation() error = %v", err)
	}
	if invitation.Status != "pending" || len(invitation.TokenHash) != 32 {
		t.Fatalf("invitation = %#v", invitation)
	}
	parsed, err := url.Parse(notifier.delivery.AcceptURL)
	if err != nil || parsed.Query().Get("token") == "" {
		t.Fatalf("accept URL = %q error=%v", notifier.delivery.AcceptURL, err)
	}
	if notifier.delivery.Email != "member@example.com" || notifier.delivery.WorkspaceName != "Studio" {
		t.Fatalf("delivery = %#v", notifier.delivery)
	}

	repo.users["member@example.com"] = &domain.DirectoryUser{ID: userID, Email: "member@example.com", IsActive: true}
	member, err := uc.AcceptInvitation(context.Background(), userID, "member@example.com", parsed.Query().Get("token"))
	if err != nil {
		t.Fatalf("AcceptInvitation() error = %v", err)
	}
	if member.TenantID != tenant.ID || member.Role != domain.RoleMember {
		t.Fatalf("member = %#v", member)
	}
	pending, err := uc.ListInvitations(context.Background(), ownerID, tenant.ID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending invitations=%#v error=%v", pending, err)
	}
}

func TestWorkspaceInvitationValidationAndDeliveryFailure(t *testing.T) {
	const ownerID = "65f061ae-6d86-4f3e-92a2-2ee137c168eb"
	repo := newFakeTenantRepo()
	notifier := &fakeInvitationNotifier{}
	uc := NewTenantUsecase(repo, WithInvitationNotifier(notifier), WithPublicWebURL("http://localhost:5173"))
	tenant, _ := uc.CreateWorkspace(context.Background(), ownerID, &domain.CreateWorkspaceRequest{Name: "Studio", Slug: "studio"})

	if _, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "member@example.com", Role: domain.RoleOwner}); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("owner invitation error = %v", err)
	}
	if _, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "not-an-email", Role: domain.RoleMember}); !errors.Is(err, ErrInvalidInvitation) {
		t.Fatalf("invalid email error = %v", err)
	}
	if _, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "member@example.com", Role: domain.RoleMember}); err != nil {
		t.Fatalf("first invitation error = %v", err)
	}
	if _, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "member@example.com", Role: domain.RoleMember}); !errors.Is(err, ErrInvitationExists) {
		t.Fatalf("duplicate invitation error = %v", err)
	}

	notifier.err = errors.New("smtp unavailable")
	failed, err := uc.CreateInvitation(context.Background(), ownerID, tenant.ID, &domain.CreateInvitationRequest{Email: "other@example.com", Role: domain.RoleMember})
	if !errors.Is(err, ErrInvitationDelivery) || failed != nil {
		t.Fatalf("delivery failure invitation=%#v error=%v", failed, err)
	}
}

func TestTransferWorkspaceOwnership(t *testing.T) {
	const (
		ownerID  = "65f061ae-6d86-4f3e-92a2-2ee137c168eb"
		targetID = "08b7daf5-21fd-4fdb-885b-97c9f6775b75"
	)
	repo := newFakeTenantRepo()
	uc := NewTenantUsecase(repo)
	tenant, _ := uc.CreateWorkspace(context.Background(), ownerID, &domain.CreateWorkspaceRequest{Name: "Studio", Slug: "studio"})
	_, _ = uc.InviteMember(context.Background(), ownerID, tenant.ID, &domain.InviteMemberRequest{UserID: targetID, Role: domain.RoleAdmin})

	if err := uc.TransferOwnership(context.Background(), targetID, tenant.ID, &domain.TransferOwnershipRequest{TargetUserID: ownerID}); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner transfer error = %v", err)
	}
	if err := uc.TransferOwnership(context.Background(), ownerID, tenant.ID, &domain.TransferOwnershipRequest{TargetUserID: targetID}); err != nil {
		t.Fatalf("TransferOwnership() error = %v", err)
	}
	if repo.members[tenant.ID][ownerID].Role != domain.RoleAdmin || repo.members[tenant.ID][targetID].Role != domain.RoleOwner {
		t.Fatalf("members after transfer = %#v", repo.members[tenant.ID])
	}
}

func TestGetUserWorkspacesReturnsRepositoryResult(t *testing.T) {
	_, uc, _ := tenantFixture(t)
	_, _ = uc.CreateWorkspace(context.Background(), "owner-1", &domain.CreateWorkspaceRequest{Name: "Second", Slug: "second"})

	workspaces, err := uc.GetUserWorkspaces(context.Background(), "owner-1")
	if err != nil {
		t.Fatalf("GetUserWorkspaces() error = %v", err)
	}
	if len(workspaces) != 2 {
		t.Fatalf("workspace count = %d, want 2", len(workspaces))
	}
}

func TestCheckPermissionForAIMediaJobs(t *testing.T) {
	_, uc, tenantID := tenantFixture(t)
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "admin-1", Role: domain.RoleAdmin})
	_, _ = uc.InviteMember(context.Background(), "owner-1", tenantID, &domain.InviteMemberRequest{UserID: "member-1", Role: domain.RoleMember})

	tests := []struct {
		name       string
		userID     string
		permission string
		wantErr    error
	}{
		{name: "owner can create ai job", userID: "owner-1", permission: "ai_job:create"},
		{name: "admin can create ai job", userID: "admin-1", permission: "ai_job:create"},
		{name: "member cannot create ai job", userID: "member-1", permission: "ai_job:create", wantErr: ErrPermissionDenied},
		{name: "member can read ai job", userID: "member-1", permission: "ai_job:read"},
		{name: "member can read ai asset", userID: "member-1", permission: "ai_asset:read"},
		{name: "stranger denied", userID: "stranger", permission: "ai_job:read", wantErr: ErrPermissionDenied},
		{name: "invalid permission", userID: "owner-1", permission: "", wantErr: ErrInvalidPermission},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := uc.CheckPermission(context.Background(), tt.userID, tenantID, tt.permission)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("CheckPermission() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func tenantFixture(t *testing.T) (*fakeTenantRepo, domain.TenantUsecase, string) {
	t.Helper()

	repo := newFakeTenantRepo()
	uc := NewTenantUsecase(repo)
	tenant, err := uc.CreateWorkspace(context.Background(), "owner-1", &domain.CreateWorkspaceRequest{Name: "Studio", Slug: "studio"})
	if err != nil {
		t.Fatalf("CreateWorkspace fixture error = %v", err)
	}
	return repo, uc, tenant.ID
}

// ctxAudit mirrors the repository: the event attached to the context is written with the change, and a failing
// audit store fails the change.
func (r *fakeTenantRepo) ctxAudit(ctx context.Context) error {
	event := domain.AuditFrom(ctx)
	if event == nil {
		return nil
	}
	if r.auditErr != nil {
		return r.auditErr
	}
	r.audits = append(r.audits, event)
	return nil
}
