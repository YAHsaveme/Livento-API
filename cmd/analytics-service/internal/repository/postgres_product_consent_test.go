package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
	"net/http"
	"net/http/httptest"
)

func TestProductUsageConsentPostgres(t *testing.T) {
	dsn := os.Getenv("LIVENTO_PRODUCT_USAGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("dedicated migrated PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	role := "product_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := admin.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE ROLE ` + role + ` NOSUPERUSER NOBYPASSRLS`)
	defer func() {
		_, _ = admin.Exec(context.Background(), `DROP OWNED BY `+role)
		_, _ = admin.Exec(context.Background(), `DROP ROLE `+role)
	}()
	exec(`GRANT USAGE ON SCHEMA public TO ` + role)
	exec(`GRANT SELECT,INSERT,UPDATE ON studio_product_usage_consents TO ` + role)
	exec(`GRANT EXECUTE ON FUNCTION studio_product_usage_consent_coverage() TO ` + role)
	exec(`GRANT SELECT(id,is_active) ON users TO ` + role)
	exec(`GRANT SELECT ON tenant_members TO ` + role)
	user, other, tenant := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1::uuid,$1::text||'@invalid.test','test'),($2::uuid,$2::text||'@invalid.test','test')`, user, other)
	defer func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = admin.Exec(context.Background(), `DELETE FROM users WHERE id IN ($1,$2)`, user, other)
	}()
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'test',$1::text,$2)`, tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'member')`, tenant, user)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE `+role); return err }
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	repo := NewProductConsentRepository(pool)
	c, err := repo.Consent(ctx, user)
	if err != nil || c.Status != "unset" {
		t.Fatalf("default %+v %v", c, err)
	}
	called := false
	if err = repo.WithGranted(ctx, user, func(time.Time) error { called = true; return nil }); !errors.Is(err, domain.ErrProductConsentRequired) || called {
		t.Fatal("unset permitted")
	}
	c, err = repo.SetConsent(ctx, user, "granted", "1")
	if err != nil || c.UpdatedAt == nil {
		t.Fatal(err)
	}
	replay, err := repo.SetConsent(ctx, user, "granted", "1")
	if err != nil || !replay.UpdatedAt.Equal(*c.UpdatedAt) {
		t.Fatal("grant replay resets consent epoch")
	}
	if err = repo.WithGranted(ctx, user, func(time.Time) error { return nil }); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, other)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM studio_product_usage_consents WHERE user_id=$1`, user).Scan(&n); err != nil || n != 0 {
		t.Fatal("RLS leaked another account")
	}
	_, err = tx.Exec(ctx, `INSERT INTO studio_product_usage_consents(user_id,status,policy_version) VALUES($1,'granted','1')`, user)
	if err == nil {
		t.Fatal("RLS accepted cross-account write")
	}
	_ = tx.Rollback(ctx)
	coverage, err := repo.Coverage(ctx)
	if err != nil || coverage.GrantedUsers == nil || *coverage.GrantedUsers < 1 || coverage.TotalUsers == nil || *coverage.TotalUsers < 2 {
		t.Fatalf("coverage %+v %v", coverage, err)
	}
	// A revocation cannot complete while an authorized write holds FOR UPDATE.
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- repo.WithGranted(ctx, user, func(time.Time) error { close(started); <-release; return nil })
	}()
	<-started
	revoked := make(chan error, 1)
	go func() { _, e := repo.SetConsent(ctx, user, "denied", "1"); revoked <- e }()
	select {
	case e := <-revoked:
		t.Fatalf("withdrawal did not wait: %v", e)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = <-revoked; err != nil {
		t.Fatal(err)
	}
	if err = repo.WithGranted(ctx, user, func(time.Time) error { t.Error("write after withdrawal"); return nil }); !errors.Is(err, domain.ErrProductConsentRequired) {
		t.Fatal(err)
	}
	// Evidence-preserving down/up and additive replay must retain a withdrawal.
	for _, path := range []string{"../../../../migrations/000088_studio_product_usage_consent.down.sql", "../../../../migrations/000088_studio_product_usage_consent.up.sql"} {
		body, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		exec(string(body))
	}
	c, err = repo.Consent(ctx, user)
	if err != nil || c.Status != "denied" {
		t.Fatal("migration replay lost withdrawal")
	}
	// Same stale token context: live DB membership and user activity win.
	req := httptest.NewRequest("POST", "/", nil)
	req = req.WithContext(context.WithValue(context.WithValue(context.WithValue(req.Context(), pkgmiddleware.UserIDKey, user), pkgmiddleware.TenantIDsKey, []string{tenant}), pkgmiddleware.TenantRoleKey, "owner"))
	check := func(want bool) {
		t.Helper()
		middleware := pkgmiddleware.CurrentWorkspaceMembership(pool)
		middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, ok, e := pkgmiddleware.CurrentWorkspaceRole(r, tenant)
			if e != nil || ok != want {
				t.Fatalf("membership=%v want=%v err=%v", ok, want, e)
			}
		})).ServeHTTP(httptest.NewRecorder(), req)
	}
	check(true)
	exec(`DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, tenant, user)
	check(false)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'member')`, tenant, user)
	exec(`UPDATE users SET is_active=false WHERE id=$1`, user)
	check(false)
}
