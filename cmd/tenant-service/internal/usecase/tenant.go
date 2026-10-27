package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

var (
	ErrTenantNotFound     = errors.New("workspace not found")
	ErrPermissionDenied   = errors.New("permission denied")
	ErrMemberExists       = errors.New("user is already a member")
	ErrCannotRemoveOwner  = errors.New("cannot remove the workspace owner")
	ErrInvalidRole        = errors.New("invalid workspace role")
	ErrInvalidPermission  = errors.New("invalid permission")
	ErrInvalidInvitation  = errors.New("invitation is invalid or expired")
	ErrInvitationExists   = errors.New("a pending invitation already exists")
	ErrInvitationDelivery = errors.New("invitation email could not be delivered")
	ErrOwnershipTransfer  = errors.New("workspace ownership transfer is invalid")
)

type tenantUsecase struct {
	repo          domain.TenantRepository
	notifier      domain.InvitationNotifier
	publicWebURL  string
	invitationTTL time.Duration
}

func defaultTenantConfig() map[string]interface{} {
	return map[string]interface{}{}
}

type Option func(*tenantUsecase)

func WithInvitationNotifier(notifier domain.InvitationNotifier) Option {
	return func(usecase *tenantUsecase) { usecase.notifier = notifier }
}

func WithPublicWebURL(publicWebURL string) Option {
	return func(usecase *tenantUsecase) {
		usecase.publicWebURL = strings.TrimRight(strings.TrimSpace(publicWebURL), "/")
	}
}

func WithInvitationTTL(ttl time.Duration) Option {
	return func(usecase *tenantUsecase) {
		if ttl > 0 {
			usecase.invitationTTL = ttl
		}
	}
}

// NewTenantUsecase creates a new tenant business logic layer.
func NewTenantUsecase(repo domain.TenantRepository, options ...Option) domain.TenantUsecase {
	usecase := &tenantUsecase{repo: repo, invitationTTL: 72 * time.Hour}
	for _, option := range options {
		if option != nil {
			option(usecase)
		}
	}
	return usecase
}

func (u *tenantUsecase) CreateWorkspace(ctx context.Context, userID string, req *domain.CreateWorkspaceRequest) (*domain.Tenant, error) {
	now := time.Now().UTC()
	tenant := &domain.Tenant{
		ID:        uuid.New().String(),
		Name:      req.Name,
		Slug:      req.Slug,
		CreatedBy: userID,
		Config:    defaultTenantConfig(),
		CreatedAt: now,
		UpdatedAt: now,
	}

	// Creator is automatically the owner
	member := &domain.TenantMember{
		TenantID: tenant.ID,
		UserID:   userID,
		Role:     domain.RoleOwner,
		JoinedAt: now,
	}

	if err := u.repo.CreateTenantWithOwner(ctx, tenant, member); err != nil {
		// The web client replays the same slug when it did not see the answer (or the user presses the button again). The
		// first call already created the workspace for this user, so answer with it instead of a unique-violation 500.
		if strings.Contains(err.Error(), "23505") {
			if mine, listErr := u.repo.GetTenantsByUserID(ctx, userID); listErr == nil {
				for _, existing := range mine {
					if existing != nil && existing.Slug == req.Slug && existing.CreatedBy == userID {
						return existing, nil
					}
				}
			}
		}
		return nil, err
	}

	return tenant, nil
}

func (u *tenantUsecase) GetWorkspace(ctx context.Context, userID, tenantID string) (*domain.Tenant, error) {
	// Verify membership
	if err := u.requireMembership(ctx, tenantID, userID); err != nil {
		return nil, err
	}

	tenant, err := u.repo.GetTenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if tenant == nil {
		return nil, ErrTenantNotFound
	}
	return tenant, nil
}

func (u *tenantUsecase) GetUserWorkspaces(ctx context.Context, userID string) ([]*domain.Tenant, error) {
	return u.repo.GetTenantsByUserID(ctx, userID)
}

func (u *tenantUsecase) UpdateWorkspace(ctx context.Context, userID, tenantID string, req *domain.UpdateWorkspaceRequest) (*domain.Tenant, error) {
	// Only owner or admin can update
	if err := u.requireRole(ctx, tenantID, userID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}

	tenant, err := u.repo.GetTenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if tenant == nil {
		return nil, ErrTenantNotFound
	}

	before := *tenant
	if req.Name != "" {
		tenant.Name = req.Name
	}
	if req.Slug != "" {
		tenant.Slug = req.Slug
	}

	var renamed []string
	if req.Name != "" && req.Name != before.Name {
		renamed = append(renamed, "name")
	}
	if req.Slug != "" && req.Slug != before.Slug {
		renamed = append(renamed, "slug")
	}
	if len(renamed) > 0 {
		ctx = withAudit(ctx, tenantID, userID, "workspace.rename", "tenant", tenantID, renamed...)
	}
	if err := u.repo.UpdateTenant(ctx, tenant); err != nil {
		return nil, err
	}
	return tenant, nil
}

func (u *tenantUsecase) DeleteWorkspace(ctx context.Context, userID, tenantID string) error {
	// Only owner can delete
	if err := u.requireRole(ctx, tenantID, userID, domain.RoleOwner); err != nil {
		return err
	}
	return u.repo.DeleteTenant(ctx, tenantID)
}

func (u *tenantUsecase) InviteMember(ctx context.Context, inviterID, tenantID string, req *domain.InviteMemberRequest) (*domain.TenantMember, error) {
	if !isAssignableRole(req.Role) {
		return nil, ErrInvalidRole
	}

	// Only owner or admin can invite
	if err := u.requireRole(ctx, tenantID, inviterID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}

	// Check if user is already a member
	existing, err := u.repo.GetMember(ctx, tenantID, req.UserID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrMemberExists
	}

	member := &domain.TenantMember{
		TenantID: tenantID,
		UserID:   req.UserID,
		Role:     req.Role,
		JoinedAt: time.Now().UTC(),
	}

	if err := u.repo.AddMember(withAudit(ctx, tenantID, inviterID, "member.add", "user", req.UserID, "role"), member); err != nil {
		return nil, err
	}
	return member, nil
}

func (u *tenantUsecase) ListMembers(ctx context.Context, userID, tenantID string) ([]*domain.TenantMember, error) {
	if err := u.requireMembership(ctx, tenantID, userID); err != nil {
		return nil, err
	}
	return u.repo.GetMembers(ctx, tenantID)
}

func (u *tenantUsecase) UpdateMemberRole(ctx context.Context, actorID, tenantID, targetUserID string, req *domain.UpdateMemberRoleRequest) error {
	if !isAssignableRole(req.Role) {
		return ErrInvalidRole
	}

	// Only owner can change roles
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner); err != nil {
		return err
	}

	target, err := u.repo.GetMember(ctx, tenantID, targetUserID)
	if err != nil {
		return err
	}
	if target == nil {
		return ErrTenantNotFound
	}
	if target.Role == domain.RoleOwner {
		return ErrOwnershipTransfer
	}

	return u.repo.UpdateMemberRole(withAudit(ctx, tenantID, actorID, "member.role_update", "user", targetUserID, "role"), tenantID, targetUserID, req.Role)
}

func (u *tenantUsecase) RemoveMember(ctx context.Context, actorID, tenantID, targetUserID string) error {
	// Only owner or admin can remove members
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return err
	}

	target, err := u.repo.GetMember(ctx, tenantID, targetUserID)
	if err != nil {
		return err
	}
	if target == nil {
		return ErrTenantNotFound
	}

	// Cannot remove the owner
	if target.Role == domain.RoleOwner {
		return ErrCannotRemoveOwner
	}
	actor, err := u.repo.GetMember(ctx, tenantID, actorID)
	if err != nil {
		return err
	}
	if actor == nil || !actor.IsActive {
		return ErrPermissionDenied
	}
	if actor.Role == domain.RoleAdmin && target.Role == domain.RoleAdmin {
		return ErrPermissionDenied
	}

	return u.repo.RemoveMember(withAudit(ctx, tenantID, actorID, "member.remove", "user", targetUserID), tenantID, targetUserID)
}

func (u *tenantUsecase) CreateInvitation(ctx context.Context, actorID, tenantID string, req *domain.CreateInvitationRequest) (*domain.WorkspaceInvitation, error) {
	if req == nil || !isAssignableRole(strings.TrimSpace(req.Role)) {
		return nil, ErrInvalidRole
	}
	address, err := mail.ParseAddress(strings.ToLower(strings.TrimSpace(req.Email)))
	if err != nil || !strings.EqualFold(address.Address, strings.TrimSpace(req.Email)) {
		return nil, ErrInvalidInvitation
	}
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}
	if u.notifier == nil || !validPublicWebURL(u.publicWebURL) {
		return nil, ErrInvitationDelivery
	}
	if user, err := u.repo.GetUserByEmail(ctx, address.Address); err != nil {
		return nil, err
	} else if user != nil {
		member, memberErr := u.repo.GetMember(ctx, tenantID, user.ID)
		if memberErr != nil {
			return nil, memberErr
		}
		if member != nil {
			return nil, ErrMemberExists
		}
	}
	token, tokenHash, err := newInvitationToken()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	invitation := &domain.WorkspaceInvitation{
		ID: uuid.NewString(), TenantID: tenantID, Email: address.Address,
		Role: strings.TrimSpace(req.Role), Status: "pending", InvitedBy: actorID,
		ExpiresAt: now.Add(u.invitationTTL), CreatedAt: now, TokenHash: tokenHash,
	}
	if err := u.repo.CreateInvitation(withAudit(ctx, tenantID, actorID, "invitation.create", "invitation", invitation.ID, "role"), invitation); err != nil {
		if strings.Contains(err.Error(), "23505") || strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			return nil, ErrInvitationExists
		}
		return nil, err
	}
	workspace, err := u.repo.GetTenantByID(ctx, tenantID)
	if err != nil || workspace == nil {
		_ = u.repo.RevokeInvitation(ctx, tenantID, invitation.ID)
		if err != nil {
			return nil, err
		}
		return nil, ErrTenantNotFound
	}
	acceptURL := u.publicWebURL + "/tham-gia?token=" + url.QueryEscape(token)
	if err := u.notifier.SendWorkspaceInvitation(ctx, domain.InvitationDelivery{
		Email: invitation.Email, WorkspaceName: workspace.Name, Role: invitation.Role,
		AcceptURL: acceptURL, ExpiresAt: invitation.ExpiresAt,
	}); err != nil {
		_ = u.repo.RevokeInvitation(ctx, tenantID, invitation.ID)
		return nil, fmt.Errorf("%w: %v", ErrInvitationDelivery, err)
	}
	return invitation, nil
}

func (u *tenantUsecase) ListInvitations(ctx context.Context, actorID, tenantID string) ([]*domain.WorkspaceInvitation, error) {
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return nil, err
	}
	return u.repo.ListInvitations(ctx, tenantID)
}

func (u *tenantUsecase) RevokeInvitation(ctx context.Context, actorID, tenantID, invitationID string) error {
	if _, err := uuid.Parse(strings.TrimSpace(invitationID)); err != nil {
		return ErrInvalidInvitation
	}
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner, domain.RoleAdmin); err != nil {
		return err
	}
	return u.repo.RevokeInvitation(withAudit(ctx, tenantID, actorID, "invitation.revoke", "invitation", invitationID), tenantID, invitationID)
}

func (u *tenantUsecase) AcceptInvitation(ctx context.Context, userID, userEmail, token string) (*domain.TenantMember, error) {
	userID, userEmail, token = strings.TrimSpace(userID), strings.ToLower(strings.TrimSpace(userEmail)), strings.TrimSpace(token)
	if _, err := uuid.Parse(userID); err != nil || userEmail == "" || len(token) < 32 || len(token) > 256 {
		return nil, ErrInvalidInvitation
	}
	hash := sha256.Sum256([]byte(token))
	// the tenant is only known inside the transaction: the repository fills it into the event
	ctx = withAudit(ctx, "", userID, "invitation.accept", "user", userID)
	member, err := u.repo.AcceptInvitation(ctx, hash[:], userEmail, userID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if member == nil {
		return nil, ErrInvalidInvitation
	}
	return member, nil
}

func (u *tenantUsecase) TransferOwnership(ctx context.Context, actorID, tenantID string, req *domain.TransferOwnershipRequest) error {
	if req == nil || strings.TrimSpace(req.TargetUserID) == "" || actorID == strings.TrimSpace(req.TargetUserID) {
		return ErrOwnershipTransfer
	}
	if err := u.requireRole(ctx, tenantID, actorID, domain.RoleOwner); err != nil {
		return err
	}
	target, err := u.repo.GetMember(ctx, tenantID, strings.TrimSpace(req.TargetUserID))
	if err != nil {
		return err
	}
	if target == nil || target.Role == domain.RoleOwner || !target.IsActive {
		return ErrOwnershipTransfer
	}
	return u.repo.TransferOwnership(withAudit(ctx, tenantID, actorID, "ownership.transfer", "user", target.UserID), tenantID, actorID, target.UserID)
}

func (u *tenantUsecase) CheckPermission(ctx context.Context, userID, tenantID, permission string) error {
	if !isValidPermission(permission) {
		return ErrInvalidPermission
	}
	member, err := u.repo.GetMember(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if member == nil || !member.IsActive {
		return ErrPermissionDenied
	}
	if !roleHasPermission(member.Role, permission) {
		return ErrPermissionDenied
	}
	return nil
}

// --- RBAC helpers ---

func (u *tenantUsecase) requireMembership(ctx context.Context, tenantID, userID string) error {
	member, err := u.repo.GetMember(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if member == nil || !member.IsActive {
		return ErrPermissionDenied
	}
	return nil
}

func (u *tenantUsecase) requireRole(ctx context.Context, tenantID, userID string, allowedRoles ...string) error {
	member, err := u.repo.GetMember(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if member == nil || !member.IsActive {
		return ErrPermissionDenied
	}

	for _, role := range allowedRoles {
		if member.Role == role {
			return nil
		}
	}
	return ErrPermissionDenied
}

func isValidRole(role string) bool {
	switch role {
	case domain.RoleOwner, domain.RoleAdmin, domain.RoleContent, domain.RoleOperator,
		domain.RoleModerator, domain.RoleViewer, domain.RoleMember:
		return true
	default:
		return false
	}
}

func isAssignableRole(role string) bool {
	return role != domain.RoleOwner && isValidRole(role)
}

func newInvitationToken() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	return token, hash[:], nil
}

func validPublicWebURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	return parsed.Scheme == "https" || (parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1"))
}

func roleHasPermission(role, permission string) bool {
	if role == domain.RoleOwner {
		return true
	}
	if role == domain.RoleAdmin {
		return true
	}
	if role == domain.RoleMember {
		// Generic fallback: members can only read
		return strings.HasSuffix(permission, ":read") || strings.HasSuffix(permission, ":list")
	}
	if role == domain.RoleViewer {
		return strings.HasSuffix(permission, ":read") || strings.HasSuffix(permission, ":list")
	}
	if role == domain.RoleContent {
		return strings.HasSuffix(permission, ":read") ||
			strings.HasSuffix(permission, ":list") ||
			strings.HasPrefix(permission, "ai_job:") ||
			strings.HasPrefix(permission, "ai_asset:") ||
			strings.HasPrefix(permission, "product:") ||
			strings.HasPrefix(permission, "script:")
	}
	if role == domain.RoleOperator {
		return strings.HasSuffix(permission, ":read") ||
			strings.HasSuffix(permission, ":list") ||
			strings.HasPrefix(permission, "stream:") ||
			strings.HasPrefix(permission, "ai_runtime:") ||
			strings.HasPrefix(permission, "broadcast:")
	}
	if role == domain.RoleModerator {
		return strings.HasSuffix(permission, ":read") ||
			strings.HasSuffix(permission, ":list") ||
			strings.HasPrefix(permission, "moderation:")
	}
	return false
}

func isValidPermission(permission string) bool {
	return len(permission) > 0
}
