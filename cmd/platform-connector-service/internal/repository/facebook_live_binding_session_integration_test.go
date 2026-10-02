package repository

import (
	"errors"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// P0-FB-012 compatibility: a session that satisfies the migration 000043
// binding fence must remain reservable by the P0-FB-009 repository operation,
// and a stale connection must still fail closed at reservation time.
func TestFacebookLiveBindingReservationAcceptsProvisionedSessionBinding(t *testing.T) {
	raw := os.Getenv("LIVENTO_STREAM_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_STREAM_TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p0_fb_012_test" {
		t.Fatal("reservation compatibility test requires a loopback livento_p0_fb_012_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("fixture %q: %v", sql, err)
		}
	}
	user, tenant, host, config, connection, session := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	page := "page-" + uuid.NewString()
	exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, user, user+"@p0-fb-012.test")
	exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'P0-FB-012', $2, $3)`, tenant, "t-"+tenant, user)
	exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	exec(`INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name, status, token_expires_at)
		VALUES ($1, $2, 'facebook', $3, 'Local fake Page', 'active', CURRENT_TIMESTAMP + INTERVAL '1 day')`, connection, tenant, page)
	exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id, status, auto_start, scheduled_start_at)
		VALUES ($1, $2, $3, $4, 'provisioned', 'facebook', $5, $6, 'scheduled', FALSE, CURRENT_TIMESTAMP + INTERVAL '1 hour')`, session, tenant, host, config, page, connection)

	repo := NewPostgresFacebookLiveBindingRepository(db, nil)
	request := domain.FacebookLiveBindingRequest{TenantID: tenant, SessionID: session, PlatformConnectionID: connection, PageID: page}
	binding, acquired, err := repo.ReserveFacebookLiveBinding(t.Context(), request)
	if err != nil || !acquired || binding.State != domain.FacebookLiveBindingStateCreating || binding.PageID != page {
		t.Fatalf("reservation = %+v acquired=%v err=%v, want new creating binding", binding, acquired, err)
	}
	again, acquired, err := repo.ReserveFacebookLiveBinding(t.Context(), request)
	if err != nil || acquired || again.ID != binding.ID {
		t.Fatalf("repeat reservation = %+v acquired=%v err=%v, want the same unacquired binding", again, acquired, err)
	}
	wrongPage := request
	wrongPage.PageID = "page-other"
	if _, _, err := repo.ReserveFacebookLiveBinding(t.Context(), wrongPage); !errors.Is(err, domain.ErrFacebookLiveBindingOwnership) {
		t.Fatalf("wrong Page reservation err = %v, want ownership error", err)
	}

	// An unrelated edit after revocation is allowed by 000043 but must not
	// restore reservation authority for a fresh session on that connection.
	exec(`UPDATE platform_connections SET status = 'disconnected' WHERE id = $1`, connection)
	exec(`UPDATE stream_sessions SET title = 'renamed after revoke' WHERE id = $1`, session)
	exec(`DELETE FROM facebook_live_bindings WHERE id = $1`, binding.ID)
	if _, _, err := repo.ReserveFacebookLiveBinding(t.Context(), request); !errors.Is(err, domain.ErrFacebookLiveBindingOwnership) {
		t.Fatalf("reservation on revoked connection err = %v, want ownership error", err)
	}
}
