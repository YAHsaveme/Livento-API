package main

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPricingTrialStartsAtDispatchAndFreezesExpiry(t *testing.T) {
	raw := os.Getenv("LIVENTO_M3_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set local pricing Postgres URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() != "55432" || !strings.HasPrefix(u.Path, "/livento_018_") {
		t.Fatal("requires disposable loopback pricing database on 55432")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user, tenant := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email,password_hash) VALUES($1,$2,'test')`, user, user+"@pricing.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'Trial',$1::text,$2::uuid)`, tenant, user); err != nil {
		t.Fatal(err)
	}
	repo := &pgRepository{commands: pool}
	draft, created, err := repo.CreateTrialCreditCommand(ctx, tenant, "trial", "admin:test")
	if err != nil || !created {
		t.Fatalf("create: %+v %v", draft, err)
	}
	if draft.AmountMS != 600000 || draft.ExpiresAt != nil || draft.GrantAvailableAt != nil || draft.ValiditySeconds == nil || *draft.ValiditySeconds != 1209600 {
		t.Fatalf("draft: %+v", draft)
	}
	// A draft may wait before dispatch without losing any of its 14 days.
	dispatched, err := repo.BeginDispatch(ctx, draft.ID, "admin:test")
	if err != nil {
		t.Fatal(err)
	}
	if dispatched.ExpiresAt == nil || dispatched.GrantAvailableAt == nil || dispatched.ExpiresAt.Sub(*dispatched.GrantAvailableAt) != 14*24*time.Hour {
		t.Fatalf("dispatch clock: %+v", dispatched)
	}
	if _, err := pool.Exec(ctx, `UPDATE platform_admin_credit_commands SET expires_at=expires_at+interval '1 day' WHERE id=$1`, draft.ID); err == nil {
		t.Fatal("expiry mutation must be refused")
	}
	reread, err := repo.GetCreditCommand(ctx, draft.ID)
	if err != nil || !reread.ExpiresAt.Equal(*dispatched.ExpiresAt) {
		t.Fatalf("retry expiry: %+v %v", reread, err)
	}
	if err := repo.FinishCreditCommand(ctx, draft.ID, "admin:test", cmdGranted, "granted", 200, ""); err != nil {
		t.Fatal(err)
	}
	customExpiry := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	custom, _, err := repo.CreateCreditCommandWithExpiry(ctx, tenant, 600000, "trial override", "admin:test", &customExpiry)
	if err != nil {
		t.Fatal(err)
	}
	custom, err = repo.BeginDispatch(ctx, custom.ID, "admin:test")
	if err != nil || custom.ExpiresAt == nil || !custom.ExpiresAt.Equal(customExpiry) {
		t.Fatalf("override lost: %+v %v", custom, err)
	}
}
