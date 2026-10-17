package httpdelivery

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/cmd/tenant-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type fakeTenantUsecase struct {
	createWorkspaceFn  func(context.Context, string, *domain.CreateWorkspaceRequest) (*domain.Tenant, error)
	getWorkspaceFn     func(context.Context, string, string) (*domain.Tenant, error)
	listWorkspacesFn   func(context.Context, string) ([]*domain.Tenant, error)
	updateWorkspaceFn  func(context.Context, string, string, *domain.UpdateWorkspaceRequest) (*domain.Tenant, error)
	deleteWorkspaceFn  func(context.Context, string, string) error
	inviteMemberFn     func(context.Context, string, string, *domain.InviteMemberRequest) (*domain.TenantMember, error)
	listMembersFn      func(context.Context, string, string) ([]*domain.TenantMember, error)
	updateMemberRoleFn func(context.Context, string, string, string, *domain.UpdateMemberRoleRequest) error
	removeMemberFn     func(context.Context, string, string, string) error
	createInvitationFn func(context.Context, string, string, *domain.CreateInvitationRequest) (*domain.WorkspaceInvitation, error)
	listInvitationsFn  func(context.Context, string, string) ([]*domain.WorkspaceInvitation, error)
	revokeInvitationFn func(context.Context, string, string, string) error
	acceptInvitationFn func(context.Context, string, string, string) (*domain.TenantMember, error)
	transferOwnerFn    func(context.Context, string, string, *domain.TransferOwnershipRequest) error
	getProfileFn       func(context.Context, string, string) (*domain.TenantProfile, error)
	updateProfileFn    func(context.Context, string, string, *domain.UpdateProfileRequest) (*domain.TenantProfile, error)
	listAuditFn        func(context.Context, string, string, int, string) ([]*domain.AuditEvent, error)
}

func (f *fakeTenantUsecase) GetProfile(ctx context.Context, userID, tenantID string) (*domain.TenantProfile, error) {
	return f.getProfileFn(ctx, userID, tenantID)
}

func (f *fakeTenantUsecase) UpdateProfile(ctx context.Context, userID, tenantID string, req *domain.UpdateProfileRequest) (*domain.TenantProfile, error) {
	return f.updateProfileFn(ctx, userID, tenantID, req)
}

func (f *fakeTenantUsecase) ListAuditEvents(ctx context.Context, userID, tenantID string, limit int, before string) ([]*domain.AuditEvent, error) {
	return f.listAuditFn(ctx, userID, tenantID, limit, before)
}

func (f *fakeTenantUsecase) CreateWorkspace(ctx context.Context, userID string, req *domain.CreateWorkspaceRequest) (*domain.Tenant, error) {
	return f.createWorkspaceFn(ctx, userID, req)
}

func (f *fakeTenantUsecase) GetWorkspace(ctx context.Context, userID, tenantID string) (*domain.Tenant, error) {
	return f.getWorkspaceFn(ctx, userID, tenantID)
}

func (f *fakeTenantUsecase) GetUserWorkspaces(ctx context.Context, userID string) ([]*domain.Tenant, error) {
	return f.listWorkspacesFn(ctx, userID)
}

func (f *fakeTenantUsecase) UpdateWorkspace(ctx context.Context, userID, tenantID string, req *domain.UpdateWorkspaceRequest) (*domain.Tenant, error) {
	return f.updateWorkspaceFn(ctx, userID, tenantID, req)
}

func (f *fakeTenantUsecase) DeleteWorkspace(ctx context.Context, userID, tenantID string) error {
	return f.deleteWorkspaceFn(ctx, userID, tenantID)
}

func (f *fakeTenantUsecase) InviteMember(ctx context.Context, inviterID, tenantID string, req *domain.InviteMemberRequest) (*domain.TenantMember, error) {
	return f.inviteMemberFn(ctx, inviterID, tenantID, req)
}

func (f *fakeTenantUsecase) ListMembers(ctx context.Context, userID, tenantID string) ([]*domain.TenantMember, error) {
	return f.listMembersFn(ctx, userID, tenantID)
}

func (f *fakeTenantUsecase) UpdateMemberRole(ctx context.Context, actorID, tenantID, targetUserID string, req *domain.UpdateMemberRoleRequest) error {
	return f.updateMemberRoleFn(ctx, actorID, tenantID, targetUserID, req)
}

func (f *fakeTenantUsecase) RemoveMember(ctx context.Context, actorID, tenantID, targetUserID string) error {
	return f.removeMemberFn(ctx, actorID, tenantID, targetUserID)
}

func (f *fakeTenantUsecase) CreateInvitation(ctx context.Context, actorID, tenantID string, req *domain.CreateInvitationRequest) (*domain.WorkspaceInvitation, error) {
	return f.createInvitationFn(ctx, actorID, tenantID, req)
}

func (f *fakeTenantUsecase) ListInvitations(ctx context.Context, actorID, tenantID string) ([]*domain.WorkspaceInvitation, error) {
	return f.listInvitationsFn(ctx, actorID, tenantID)
}

func (f *fakeTenantUsecase) RevokeInvitation(ctx context.Context, actorID, tenantID, invitationID string) error {
	return f.revokeInvitationFn(ctx, actorID, tenantID, invitationID)
}

func (f *fakeTenantUsecase) AcceptInvitation(ctx context.Context, userID, userEmail, token string) (*domain.TenantMember, error) {
	return f.acceptInvitationFn(ctx, userID, userEmail, token)
}

func (f *fakeTenantUsecase) TransferOwnership(ctx context.Context, actorID, tenantID string, req *domain.TransferOwnershipRequest) error {
	return f.transferOwnerFn(ctx, actorID, tenantID, req)
}

func (f *fakeTenantUsecase) CheckPermission(context.Context, string, string, string) error {
	return nil
}

func TestWorkspaceRoutesRequireAuthentication(t *testing.T) {
	router := tenantRouter(&fakeTenantUsecase{})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/workspaces/", nil)

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestCreateWorkspaceHTTP(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		createFn   func(context.Context, string, *domain.CreateWorkspaceRequest) (*domain.Tenant, error)
		wantStatus int
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing slug", body: `{"name":"Studio"}`, wantStatus: http.StatusBadRequest},
		{
			name: "usecase error",
			body: `{"name":"Studio","slug":"studio"}`,
			createFn: func(context.Context, string, *domain.CreateWorkspaceRequest) (*domain.Tenant, error) {
				return nil, errors.New("database unavailable")
			},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "success",
			body: `{"name":"Studio","slug":"studio"}`,
			createFn: func(_ context.Context, userID string, req *domain.CreateWorkspaceRequest) (*domain.Tenant, error) {
				if userID != "user-1" || req.Name != "Studio" || req.Slug != "studio" {
					t.Fatalf("userID=%q req=%#v", userID, req)
				}
				return &domain.Tenant{ID: "tenant-1", Name: req.Name, Slug: req.Slug, CreatedBy: userID}, nil
			},
			wantStatus: http.StatusCreated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := tenantRouter(&fakeTenantUsecase{createWorkspaceFn: tt.createFn})
			rec := httptest.NewRecorder()
			req := authedRequest(http.MethodPost, "/workspaces/", tt.body)

			router.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestWorkspaceCRUDHTTP(t *testing.T) {
	t.Run("list workspaces", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			listWorkspacesFn: func(_ context.Context, userID string) ([]*domain.Tenant, error) {
				if userID != "user-1" {
					t.Fatalf("userID = %q", userID)
				}
				return []*domain.Tenant{{ID: "tenant-1", Name: "Studio"}}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodGet, "/workspaces/", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("get not found", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			getWorkspaceFn: func(context.Context, string, string) (*domain.Tenant, error) {
				return nil, usecase.ErrTenantNotFound
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodGet, "/workspaces/tenant-1/", ""))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("update success", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			updateWorkspaceFn: func(_ context.Context, userID, tenantID string, req *domain.UpdateWorkspaceRequest) (*domain.Tenant, error) {
				if userID != "user-1" || tenantID != "tenant-1" || req.Name != "Updated" {
					t.Fatalf("userID=%q tenantID=%q req=%#v", userID, tenantID, req)
				}
				return &domain.Tenant{ID: tenantID, Name: req.Name}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPut, "/workspaces/tenant-1/", `{"name":"Updated"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("delete permission denied", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			deleteWorkspaceFn: func(context.Context, string, string) error {
				return usecase.ErrPermissionDenied
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodDelete, "/workspaces/tenant-1/", ""))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})
}

func TestMemberRoutesHTTP(t *testing.T) {
	t.Run("invite conflict", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			inviteMemberFn: func(context.Context, string, string, *domain.InviteMemberRequest) (*domain.TenantMember, error) {
				return nil, usecase.ErrMemberExists
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPost, "/workspaces/tenant-1/members/", `{"user_id":"user-2","role":"member"}`))
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
	})

	t.Run("invite validation", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPost, "/workspaces/tenant-1/members/", `{"user_id":"user-2"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("list members", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			listMembersFn: func(context.Context, string, string) ([]*domain.TenantMember, error) {
				return []*domain.TenantMember{{TenantID: "tenant-1", UserID: "user-1", Role: domain.RoleOwner}}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodGet, "/workspaces/tenant-1/members/", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("update role invalid role", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			updateMemberRoleFn: func(context.Context, string, string, string, *domain.UpdateMemberRoleRequest) error {
				return usecase.ErrInvalidRole
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPut, "/workspaces/tenant-1/members/user-2", `{"role":"viewer"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("remove owner forbidden", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			removeMemberFn: func(context.Context, string, string, string) error {
				return usecase.ErrCannotRemoveOwner
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodDelete, "/workspaces/tenant-1/members/owner-1", ""))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})
}

func TestInvitationRoutesHTTP(t *testing.T) {
	t.Run("create invitation", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			createInvitationFn: func(_ context.Context, actorID, tenantID string, req *domain.CreateInvitationRequest) (*domain.WorkspaceInvitation, error) {
				if actorID != "user-1" || tenantID != "tenant-1" || req.Email != "member@example.com" || req.Role != domain.RoleMember {
					t.Fatalf("actorID=%q tenantID=%q req=%#v", actorID, tenantID, req)
				}
				return &domain.WorkspaceInvitation{ID: "invite-1", TenantID: tenantID, Email: req.Email, Role: req.Role, Status: "pending"}, nil
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPost, "/workspaces/tenant-1/invitations/", `{"email":"member@example.com","role":"member"}`))
		if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "token_hash") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("accept invalid invitation", func(t *testing.T) {
		router := tenantRouter(&fakeTenantUsecase{
			acceptInvitationFn: func(context.Context, string, string, string) (*domain.TenantMember, error) {
				return nil, usecase.ErrInvalidInvitation
			},
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authedRequest(http.MethodPost, "/workspaces/invitations/accept", `{"token":"invalid"}`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func tenantRouter(uc *fakeTenantUsecase) *chi.Mux {
	withTenantDefaults(uc)
	router := chi.NewRouter()
	NewTenantHandler(uc, config.JWTConfig{Secret: "tenant-secret"}).RegisterRoutes(router)
	return router
}

func withTenantDefaults(uc *fakeTenantUsecase) {
	if uc.createWorkspaceFn == nil {
		uc.createWorkspaceFn = func(context.Context, string, *domain.CreateWorkspaceRequest) (*domain.Tenant, error) {
			return &domain.Tenant{ID: "tenant-1", Name: "Studio", Slug: "studio"}, nil
		}
	}
	if uc.getWorkspaceFn == nil {
		uc.getWorkspaceFn = func(context.Context, string, string) (*domain.Tenant, error) {
			return &domain.Tenant{ID: "tenant-1", Name: "Studio"}, nil
		}
	}
	if uc.listWorkspacesFn == nil {
		uc.listWorkspacesFn = func(context.Context, string) ([]*domain.Tenant, error) {
			return []*domain.Tenant{{ID: "tenant-1", Name: "Studio"}}, nil
		}
	}
	if uc.updateWorkspaceFn == nil {
		uc.updateWorkspaceFn = func(context.Context, string, string, *domain.UpdateWorkspaceRequest) (*domain.Tenant, error) {
			return &domain.Tenant{ID: "tenant-1", Name: "Studio"}, nil
		}
	}
	if uc.deleteWorkspaceFn == nil {
		uc.deleteWorkspaceFn = func(context.Context, string, string) error { return nil }
	}
	if uc.inviteMemberFn == nil {
		uc.inviteMemberFn = func(context.Context, string, string, *domain.InviteMemberRequest) (*domain.TenantMember, error) {
			return &domain.TenantMember{TenantID: "tenant-1", UserID: "user-2", Role: domain.RoleMember}, nil
		}
	}
	if uc.listMembersFn == nil {
		uc.listMembersFn = func(context.Context, string, string) ([]*domain.TenantMember, error) {
			return []*domain.TenantMember{{TenantID: "tenant-1", UserID: "user-1", Role: domain.RoleOwner}}, nil
		}
	}
	if uc.updateMemberRoleFn == nil {
		uc.updateMemberRoleFn = func(context.Context, string, string, string, *domain.UpdateMemberRoleRequest) error { return nil }
	}
	if uc.removeMemberFn == nil {
		uc.removeMemberFn = func(context.Context, string, string, string) error { return nil }
	}
	if uc.createInvitationFn == nil {
		uc.createInvitationFn = func(context.Context, string, string, *domain.CreateInvitationRequest) (*domain.WorkspaceInvitation, error) {
			return &domain.WorkspaceInvitation{ID: "invite-1", TenantID: "tenant-1", Status: "pending"}, nil
		}
	}
	if uc.listInvitationsFn == nil {
		uc.listInvitationsFn = func(context.Context, string, string) ([]*domain.WorkspaceInvitation, error) {
			return []*domain.WorkspaceInvitation{}, nil
		}
	}
	if uc.revokeInvitationFn == nil {
		uc.revokeInvitationFn = func(context.Context, string, string, string) error { return nil }
	}
	if uc.acceptInvitationFn == nil {
		uc.acceptInvitationFn = func(context.Context, string, string, string) (*domain.TenantMember, error) {
			return &domain.TenantMember{TenantID: "tenant-1", UserID: "user-1", Role: domain.RoleMember}, nil
		}
	}
	if uc.transferOwnerFn == nil {
		uc.transferOwnerFn = func(context.Context, string, string, *domain.TransferOwnershipRequest) error { return nil }
	}
}

func authedRequest(method, path, body string) *http.Request {
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+tenantJWT())
	return req
}

func tenantJWT() string {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		UserID:           "user-1",
		Email:            "user@example.com",
	})
	tokenString, err := token.SignedString([]byte("tenant-secret"))
	if err != nil {
		panic(err)
	}
	return tokenString
}
