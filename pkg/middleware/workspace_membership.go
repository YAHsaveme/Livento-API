package middleware

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type workspaceLookup func(context.Context, string, string) (string, error)

const workspaceLookupKey contextKey = "workspace_lookup"

// CurrentWorkspaceMembership installs a request-scoped lookup, used only after
// Auth and WorkspaceContext have identified the user and route tenant. No cache:
// removal, disablement and role changes apply on the next request.
func CurrentWorkspaceMembership(db *pgxpool.Pool) func(http.Handler) http.Handler {
	return withWorkspaceLookup(func(ctx context.Context, tenantID, userID string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		tx, err := db.Begin(ctx)
		if err != nil {
			return "", err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true)`, tenantID); err != nil {
			return "", err
		}
		var role string
		err = tx.QueryRow(ctx, `SELECT m.role FROM tenant_members m JOIN users u ON u.id=m.user_id
   WHERE m.tenant_id=$1 AND m.user_id=$2 AND u.is_active`, tenantID, userID).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return role, err
	})
}

// WorkspaceLookupFunc installs a custom membership lookup (tests and non-Postgres callers).
func WorkspaceLookupFunc(f func(context.Context, string, string) (string, error)) func(http.Handler) http.Handler {
	return withWorkspaceLookup(f)
}

func withWorkspaceLookup(lookup workspaceLookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), workspaceLookupKey, lookup)))
		})
	}
}

// CurrentWorkspaceRole returns the caller's present role in tenantID for routes
// that take the tenant from a body or custom path instead of WorkspaceContext.
// The token must carry the tenant (so tokens without tenant scope are refused);
// when CurrentWorkspaceMembership is installed the database is authoritative.
// ok=false with a nil error means access is denied.
func CurrentWorkspaceRole(r *http.Request, tenantID string) (role string, ok bool, err error) {
	if tenantID == "" || GetUserID(r.Context()) == "" || !HasTenant(r.Context(), tenantID) {
		return "", false, nil
	}
	role = GetTenantRoleFor(r.Context(), tenantID)
	if lookup, has := r.Context().Value(workspaceLookupKey).(workspaceLookup); has {
		if role, err = lookup(r.Context(), tenantID, GetUserID(r.Context())); err != nil {
			return "", false, err
		}
	}
	return role, role != "", nil
}
