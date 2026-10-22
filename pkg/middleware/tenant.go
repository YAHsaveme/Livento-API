package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

const (
	TenantIDKey    contextKey = "tenant_id"
	TenantRoleKey  contextKey = "tenant_role"
	TenantIDsKey   contextKey = "tenant_ids"
	ClaimsKey      contextKey = "jwt_claims"
	PermissionsKey contextKey = "permissions"
	TenantRolesKey contextKey = "tenant_roles"
)

// WorkspaceContext binds the tenant in the route to an authorization scope in the JWT.
// It must run after Auth and inside a route that defines {tenantID}.
func WorkspaceContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
		if tenantID == "" {
			http.Error(w, "Bad Request: missing tenant id", http.StatusBadRequest)
			return
		}
		if !HasTenant(r.Context(), tenantID) {
			http.Error(w, "Forbidden: workspace access denied", http.StatusForbidden)
			return
		}
		role := GetTenantRoleFor(r.Context(), tenantID)
		if lookup, ok := r.Context().Value(workspaceLookupKey).(workspaceLookup); ok {
			var err error
			role, err = lookup(r.Context(), tenantID, GetUserID(r.Context()))
			if err != nil {
				http.Error(w, "Chưa thể kiểm tra quyền workspace. Vui lòng thử lại.", http.StatusServiceUnavailable)
				return
			}
		}
		if role == "" {
			http.Error(w, "Forbidden: workspace role is missing", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), TenantIDKey, tenantID)
		ctx = context.WithValue(ctx, TenantRoleKey, role)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func TenantContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID := GetTenantID(r.Context())
		if tenantID == "" {
			http.Error(w, "Forbidden: missing tenant_id in token", http.StatusForbidden)
			return
		}

		// Role is already extracted from the JWT and placed in the context by Auth middleware.
		// No need to inject headers.
		next.ServeHTTP(w, r)
	})
}

func GetTenantID(ctx context.Context) string {
	if val, ok := ctx.Value(TenantIDKey).(string); ok {
		return val
	}
	return ""
}

func GetTenantIDs(ctx context.Context) []string {
	if val, ok := ctx.Value(TenantIDsKey).([]string); ok {
		return append([]string(nil), val...)
	}
	if tenantID := GetTenantID(ctx); tenantID != "" {
		return []string{tenantID}
	}
	return nil
}

func GetTenantRole(ctx context.Context) string {
	if val, ok := ctx.Value(TenantRoleKey).(string); ok {
		return val
	}
	return ""
}

func GetTenantRoleFor(ctx context.Context, tenantID string) string {
	if roles, ok := ctx.Value(TenantRolesKey).(map[string]string); ok {
		return strings.TrimSpace(roles[strings.TrimSpace(tenantID)])
	}
	if GetTenantID(ctx) == strings.TrimSpace(tenantID) {
		return GetTenantRole(ctx)
	}
	return ""
}

func GetPermissions(ctx context.Context) []string {
	if val, ok := ctx.Value(PermissionsKey).([]string); ok {
		return append([]string(nil), val...)
	}
	return nil
}

func HasTenant(ctx context.Context, tenantID string) bool {
	for _, allowed := range GetTenantIDs(ctx) {
		if allowed == tenantID {
			return true
		}
	}
	return false
}

func HasPermission(ctx context.Context, permissions ...string) bool {
	granted := GetPermissions(ctx)
	if len(granted) == 0 || len(permissions) == 0 {
		return false
	}
	for _, have := range granted {
		for _, want := range permissions {
			if have == want {
				return true
			}
		}
	}
	return false
}

func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			currentRole := GetTenantRole(r.Context())

			for _, role := range roles {
				if role == currentRole {
					next.ServeHTTP(w, r)
					return
				}
			}

			http.Error(w, "Forbidden: insufficient role", http.StatusForbidden)
		})
	}
}
