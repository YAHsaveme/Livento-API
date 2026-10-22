package middleware

import (
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/config"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresWorkspaceRevocation(t *testing.T) {
	dsn := os.Getenv("LIVENTO_M5_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if !strings.Contains(dsn, "127.0.0.1:") {
		t.Fatal("local database required")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, tenant := uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'fixture')`, user, user+"@fixture.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'fixture',$3,$2)`, tenant, user, "fixture-"+tenant)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'admin')`, tenant, user)
	cfg := config.JWTConfig{Secret: "fixture"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, Claims{RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}, TokenType: "access", UserID: user, TenantIDs: []string{tenant}, TenantRoles: map[string]string{tenant: "admin"}}).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Use(CurrentWorkspaceMembership(db))
	r.Route("/workspaces/{tenantID}", func(r chi.Router) {
		r.Use(Auth(cfg))
		r.Use(WorkspaceContext)
		r.Use(RequireRole("owner", "admin", "operator"))
		r.Post("/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	})
	call := func(want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/workspaces/"+tenant+"/stop", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("status=%d want=%d: %s", w.Code, want, w.Body)
		}
	}
	call(204)
	exec(`UPDATE tenant_members SET role='viewer' WHERE tenant_id=$1 AND user_id=$2`, tenant, user)
	call(403)
	exec(`UPDATE tenant_members SET role='operator' WHERE tenant_id=$1 AND user_id=$2`, tenant, user)
	call(204)
	exec(`UPDATE users SET is_active=false WHERE id=$1`, user)
	call(403)
	exec(`UPDATE users SET is_active=true WHERE id=$1`, user)
	exec(`DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, tenant, user)
	call(403)
}
