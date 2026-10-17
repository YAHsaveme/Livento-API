package domain

import (
	"context"
	"time"
)

// Role constants for RBAC.
const (
	RoleOwner     = "owner"
	RoleAdmin     = "admin"
	RoleContent   = "content"
	RoleOperator  = "operator"
	RoleModerator = "moderator"
	RoleViewer    = "viewer"
	RoleMember    = "member"
)

// Permission constants can be defined generically if needed,
// but specific domain permissions should be avoided here to prevent coupling.

type Tenant struct {
	ID        string                 `json:"id"`
	Name      string                 `json:"name"`
	Slug      string                 `json:"slug"`
	CreatedBy string                 `json:"created_by"`
	Config    map[string]interface{} `json:"config"`
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
}

// TenantMember represents a user's membership in a tenant.
type TenantMember struct {
	ID       string    `json:"id"`
	TenantID string    `json:"tenant_id"`
	UserID   string    `json:"user_id"`
	Role     string    `json:"role"`
	Email    string    `json:"email"`
	FullName string    `json:"full_name,omitempty"`
	IsActive bool      `json:"is_active"`
	JoinedAt time.Time `json:"joined_at"`
}

type DirectoryUser struct {
	ID       string
	Email    string
	FullName string
	IsActive bool
}

type WorkspaceInvitation struct {
	ID         string     `json:"id"`
	TenantID   string     `json:"tenant_id"`
	Email      string     `json:"email"`
	Role       string     `json:"role"`
	Status     string     `json:"status"`
	InvitedBy  string     `json:"invited_by"`
	ExpiresAt  time.Time  `json:"expires_at"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	TokenHash  []byte     `json:"-"`
}

type InvitationDelivery struct {
	Email         string
	WorkspaceName string
	Role          string
	AcceptURL     string
	ExpiresAt     time.Time
}

type InvitationNotifier interface {
	SendWorkspaceInvitation(ctx context.Context, delivery InvitationDelivery) error
}

// CreateWorkspaceRequest is the payload for creating a workspace.
type CreateWorkspaceRequest struct {
	Name string `json:"name" validate:"required"`
	Slug string `json:"slug" validate:"required"`
}

// UpdateWorkspaceRequest is the payload for updating a workspace.
type UpdateWorkspaceRequest struct {
	Name string `json:"name,omitempty"`
	Slug string `json:"slug,omitempty"`
}

// InviteMemberRequest is the payload for inviting a user to a workspace.
type InviteMemberRequest struct {
	UserID string `json:"user_id" validate:"required"`
	Role   string `json:"role" validate:"required"`
}

// UpdateMemberRoleRequest is the payload for changing a member's role.
type UpdateMemberRoleRequest struct {
	Role string `json:"role" validate:"required"`
}

type CreateInvitationRequest struct {
	Email string `json:"email" validate:"required,email"`
	Role  string `json:"role" validate:"required"`
}

type AcceptInvitationRequest struct {
	Token string `json:"token" validate:"required"`
}

type TransferOwnershipRequest struct {
	TargetUserID string `json:"target_user_id" validate:"required"`
}

// TenantProfile is the business profile of a tenant. Empty strings mean "not set".
type TenantProfile struct {
	TenantID     string    `json:"tenant_id"`
	LegalName    string    `json:"legal_name"`
	TaxID        string    `json:"tax_id"`
	Phone        string    `json:"phone"`
	Address      string    `json:"address"`
	ContactEmail string    `json:"contact_email"`
	LogoURL      *string   `json:"logo_url"`
	UpdatedBy    string    `json:"updated_by,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// UpdateProfileRequest replaces the editable business fields (an empty value clears the field).
type UpdateProfileRequest struct {
	LegalName    string `json:"legal_name"`
	TaxID        string `json:"tax_id"`
	Phone        string `json:"phone"`
	Address      string `json:"address"`
	ContactEmail string `json:"contact_email"`
}

// AuditEvent is one append-only record of a tenant-level change. ChangedFields names fields, never values.
type AuditEvent struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	ActorUserID   string    `json:"actor_user_id,omitempty"`
	Action        string    `json:"action"`
	TargetType    string    `json:"target_type,omitempty"`
	TargetID      string    `json:"target_id,omitempty"`
	ChangedFields []string  `json:"changed_fields"`
	CreatedAt     time.Time `json:"created_at"`
}

// TenantRepository defines the data access contract for tenants.
type TenantRepository interface {
	CreateTenant(ctx context.Context, tenant *Tenant) error
	CreateTenantWithOwner(ctx context.Context, tenant *Tenant, member *TenantMember) error
	GetTenantByID(ctx context.Context, id string) (*Tenant, error)
	GetTenantsByUserID(ctx context.Context, userID string) ([]*Tenant, error)
	UpdateTenant(ctx context.Context, tenant *Tenant) error
	DeleteTenant(ctx context.Context, id string) error

	AddMember(ctx context.Context, member *TenantMember) error
	GetMember(ctx context.Context, tenantID, userID string) (*TenantMember, error)
	GetMembers(ctx context.Context, tenantID string) ([]*TenantMember, error)
	UpdateMemberRole(ctx context.Context, tenantID, userID, role string) error
	RemoveMember(ctx context.Context, tenantID, userID string) error
	GetUserByEmail(ctx context.Context, email string) (*DirectoryUser, error)
	CreateInvitation(ctx context.Context, invitation *WorkspaceInvitation) error
	ListInvitations(ctx context.Context, tenantID string) ([]*WorkspaceInvitation, error)
	RevokeInvitation(ctx context.Context, tenantID, invitationID string) error
	AcceptInvitation(ctx context.Context, tokenHash []byte, email, userID string, now time.Time) (*TenantMember, error)
	TransferOwnership(ctx context.Context, tenantID, currentOwnerID, targetUserID string) error

	GetProfile(ctx context.Context, tenantID string) (*TenantProfile, error)
	SaveProfileAudited(ctx context.Context, profile *TenantProfile) (*TenantProfile, error)
	RecordAudit(ctx context.Context, event *AuditEvent) error
	ListAuditEvents(ctx context.Context, tenantID string, limit int, before string) ([]*AuditEvent, error)
}

// TenantUsecase defines the business logic contract for tenants.
type TenantUsecase interface {
	CreateWorkspace(ctx context.Context, userID string, req *CreateWorkspaceRequest) (*Tenant, error)
	GetWorkspace(ctx context.Context, userID, tenantID string) (*Tenant, error)
	GetUserWorkspaces(ctx context.Context, userID string) ([]*Tenant, error)
	UpdateWorkspace(ctx context.Context, userID, tenantID string, req *UpdateWorkspaceRequest) (*Tenant, error)
	DeleteWorkspace(ctx context.Context, userID, tenantID string) error

	InviteMember(ctx context.Context, inviterID, tenantID string, req *InviteMemberRequest) (*TenantMember, error)
	ListMembers(ctx context.Context, userID, tenantID string) ([]*TenantMember, error)
	UpdateMemberRole(ctx context.Context, actorID, tenantID, targetUserID string, req *UpdateMemberRoleRequest) error
	RemoveMember(ctx context.Context, actorID, tenantID, targetUserID string) error
	CreateInvitation(ctx context.Context, actorID, tenantID string, req *CreateInvitationRequest) (*WorkspaceInvitation, error)
	ListInvitations(ctx context.Context, actorID, tenantID string) ([]*WorkspaceInvitation, error)
	RevokeInvitation(ctx context.Context, actorID, tenantID, invitationID string) error
	AcceptInvitation(ctx context.Context, userID, userEmail, token string) (*TenantMember, error)
	TransferOwnership(ctx context.Context, actorID, tenantID string, req *TransferOwnershipRequest) error
	CheckPermission(ctx context.Context, userID, tenantID, permission string) error

	GetProfile(ctx context.Context, userID, tenantID string) (*TenantProfile, error)
	UpdateProfile(ctx context.Context, userID, tenantID string, req *UpdateProfileRequest) (*TenantProfile, error)
	ListAuditEvents(ctx context.Context, userID, tenantID string, limit int, before string) ([]*AuditEvent, error)
}
