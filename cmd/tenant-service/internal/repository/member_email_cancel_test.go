package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

func (e *profileEnv) addMember(t *testing.T) string {
	t.Helper()
	var u string
	if err := e.db.QueryRow(context.Background(), `INSERT INTO users (email, password_hash, full_name) VALUES ($1, 'x', 'N') RETURNING id`, uuid.NewString()+"@example.com").Scan(&u); err != nil {
		t.Fatal(err)
	}
	m := &domain.TenantMember{TenantID: e.tenant, UserID: u, Role: domain.RoleViewer, JoinedAt: time.Now().UTC()}
	if err := e.repo.AddMember(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestMemberRemovalCancelsOnlyThatTenantsPendingEmails(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	user := e.addMember(t)
	other := uuid.NewString()
	e.newTenant(t, other)
	seed := func(key string, tenant, recipient any, tmpl, status string) {
		t.Helper()
		sent := "NULL"
		if status == "sent" {
			sent = "now()"
		}
		if _, err := e.db.Exec(ctx, `INSERT INTO email_outbox (tenant_id, recipient_user_id, to_email, template, dedupe_key, status, sent_at)
			VALUES ($1, $2, 'a@example.test', $3, $4, $5, `+sent+`)`, tenant, recipient, tmpl, key+e.tenant, status); err != nil {
			t.Fatal(err)
		}
	}
	seed("hit", e.tenant, user, "balance_low", "pending")
	seed("other-tenant", other, user, "balance_low", "pending")
	seed("no-tenant", nil, user, "password_reset", "pending")
	seed("sent", e.tenant, user, "balance_low", "sent")
	seed("team", e.tenant, user, "media_team_new_order", "pending")
	seed("team-null", e.tenant, nil, "media_team_new_order", "pending")
	seed("someone-else", e.tenant, e.user, "balance_low", "pending")
	for i := 0; i < 2; i++ { // the second call is a no-op removal and must stay harmless
		if err := e.repo.RemoveMember(ctx, e.tenant, user); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"hit": "cancelled", "other-tenant": "pending", "no-tenant": "pending", "sent": "sent",
		"team": "pending", "team-null": "pending", "someone-else": "pending"}
	for k, v := range want {
		var got string
		if err := e.db.QueryRow(ctx, `SELECT status FROM email_outbox WHERE dedupe_key=$1`, k+e.tenant).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != v {
			t.Errorf("%s: got %s want %s", k, got, v)
		}
	}
}

type failingOutboxDB struct{ *pgxpool.Pool }

func (f failingOutboxDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "email_outbox") {
		return pgconn.CommandTag{}, errors.New("boom")
	}
	return f.Pool.Exec(ctx, sql, args...)
}

func TestMemberRemovalSucceedsWhenEmailCleanupFails(t *testing.T) {
	e := newProfileEnv(t)
	user := e.addMember(t)
	repo := NewPostgresTenantRepository(failingOutboxDB{e.db})
	if err := repo.RemoveMember(context.Background(), e.tenant, user); err != nil {
		t.Fatalf("removal must not fail on a cleanup error: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, e.tenant, user); n != 0 {
		t.Fatal("member must be removed")
	}
}
