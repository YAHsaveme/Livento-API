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

func withWorkspaceLookup(lookup workspaceLookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), workspaceLookupKey, lookup)))
		})
	}
}
