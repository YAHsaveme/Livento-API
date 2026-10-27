package main

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// Real-Postgres proof of the operator credential store (migration 000092). Same disposable database as the avatar suite
// (LIVENTO_AVATAR_TEST_DATABASE_URL, superuser, local livento_*); skipped when it is not set.
func TestOperatorCredentialStoreOnPostgres(t *testing.T) {
	raw := avatarTestURL(t, "LIVENTO_AVATAR_TEST_DATABASE_URL")
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, sql := range []string{a2MigrationSQL(t, "000092_admin_live_session_and_password_routes.up.sql")} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("migration 000092 up: %v", err)
		}
	}
	if _, err := admin.Exec(ctx, `DELETE FROM public.platform_admin_login_credential`); err != nil {
		t.Fatal(err)
	}
	var group string
	if err := admin.QueryRow(ctx, `SELECT 'platform_admin_credentials_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group); err != nil {
		t.Fatal(err)
	}
	user := "cred_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	if _, err := admin.Exec(ctx, `CREATE ROLE `+user+` LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'credpw'`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `GRANT `+group+` TO `+user); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	u.User = url.UserPassword(user, "credpw")
	login, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		login.Close()
		_, _ = admin.Exec(ctx, `DROP OWNED BY `+user)
		_, _ = admin.Exec(ctx, `DROP ROLE `+user)
	}()
	if err := validateCredentialRole(ctx, login); err != nil {
		t.Fatalf("the provisioned role must pass its own safety check: %v", err)
	}
	repo := &pgRepository{credentials: login}
	if _, _, found, err := repo.LoadCredential(ctx); err != nil || found {
		t.Fatalf("empty store: found=%v err=%v", found, err)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("one passphrase"), bcrypt.MinCost)
	operator := "11111111-1111-4111-8111-111111111111"
	if err := repo.SaveCredential(ctx, string(hash), 0, operator); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveCredential(ctx, string(hash), 0, operator); err != errCredentialConflict {
		t.Fatalf("a second first-write must conflict: %v", err)
	}
	got, version, found, err := repo.LoadCredential(ctx)
	if err != nil || !found || version != 1 || got != string(hash) {
		t.Fatalf("%v %d %v", err, version, found)
	}
	next, _ := bcrypt.GenerateFromPassword([]byte("two passphrase"), bcrypt.MinCost)
	if err := repo.SaveCredential(ctx, string(next), 7, operator); err != errCredentialConflict {
		t.Fatalf("stale version must conflict: %v", err)
	}
	if err := repo.SaveCredential(ctx, string(next), 1, operator); err != nil {
		t.Fatal(err)
	}
	if _, version, _, _ := repo.LoadCredential(ctx); version != 2 {
		t.Fatalf("version %d", version)
	}
	// The database refuses anything that is not a bcrypt hash and any operator that is not a UUID.
	if err := repo.SaveCredential(ctx, "plain text password", 2, operator); err == nil {
		t.Fatal("a non-bcrypt value was stored")
	}
	if err := repo.SaveCredential(ctx, string(next), 2, "someone"); err == nil {
		t.Fatal("a non-UUID operator was stored")
	}
	// The role can neither delete nor touch anything else.
	if _, err := login.Exec(ctx, `DELETE FROM public.platform_admin_login_credential`); err == nil {
		t.Fatal("the credential role could delete the row")
	}
	if _, err := login.Exec(ctx, `SELECT 1 FROM public.platform_admin_audit LIMIT 1`); err == nil {
		t.Fatal("the credential role could read the audit table")
	}
	// Down keeps a stored password (and its table) instead of silently reverting to the environment password.
	if _, err := admin.Exec(ctx, a2MigrationSQL(t, "000092_admin_live_session_and_password_routes.down.sql")); err != nil {
		t.Fatalf("down must never fail: %v", err)
	}
	var kept int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_login_credential`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("down dropped the stored password: %d %v", kept, err)
	}
	if _, err := admin.Exec(ctx, a2MigrationSQL(t, "000092_admin_live_session_and_password_routes.up.sql")); err != nil {
		t.Fatalf("up is re-runnable: %v", err)
	}
}
