package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"net/url"
	"os"
	"sync"
	"testing"
)

func profileTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv("LIVENTO_028_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("BLOCKED_BY_HOST: mandatory isolated PostgreSQL migration/owner command proof")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/livento_028_verify" {
		t.Fatal("isolated loopback database required")
	}
	db, err := pgxpool.New(context.Background(), raw)
	if err != nil {
		t.Fatal("invalid database configuration")
	}
	t.Cleanup(db.Close)
	return db
}
func TestTask3ProfileRepositoryPostgresDefaultsCASReplayAudit(t *testing.T) {
	db := profileTestDB(t)
	ctx := context.Background()
	user, tenant := uuid.NewString(), uuid.NewString()
	if _, err := db.Exec(ctx, `INSERT INTO users(id,email,password_hash) VALUES($1,$2,'TEST_ONLY')`, user, user+"@invalid.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'Enterprise Retail Shop',$1::text,$2::uuid)`, tenant, user); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresRepository(db)
	p, err := repo.BusinessProfile(ctx, tenant)
	if err != nil || p != domain.UnknownBusinessProfile() {
		t.Fatalf("missing profile must stay unknown without inferred name: %+v %v", p, err)
	}
	zero := int64(0)
	in := domain.BusinessProfileChange{BusinessProfile: domain.BusinessProfile{AccountKind: "organization", OrganizationKind: "retail_shop", OperatingScale: "micro", Provenance: "imported_verified"}, ExpectedVersion: &zero, Purpose: "classification_review"}
	actor := admincommand.Actor{Subject: uuid.NewString(), Session: uuid.NewString()}
	key := uuid.NewString()
	first, err := repo.ChangeBusinessProfile(ctx, actor, tenant, key, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := repo.ChangeBusinessProfile(ctx, actor, tenant, key, in)
	if err != nil {
		t.Fatal(err)
	}
	var a, b domain.BusinessProfile
	if json.Unmarshal(first, &a) != nil || json.Unmarshal(again, &b) != nil || a.Version != 1 || b.Version != 1 || a.UpdatedAt == nil || b.UpdatedAt == nil || !a.UpdatedAt.Equal(*b.UpdatedAt) || a.Provenance != "imported_verified" {
		t.Fatal("retry/provenance receipt lost")
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM customer_management_commands WHERE operator_subject_id=$1 AND idempotency_key=$2`, actor.Subject, key).Scan(&count); err != nil || count != 1 {
		t.Fatal("mutation must have exactly one durable audit receipt")
	}
	if _, err := repo.ChangeBusinessProfile(ctx, actor, tenant, uuid.NewString(), in); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatalf("stale precondition accepted: %v", err)
	}
	in.OperatingScale = "enterprise"
	if _, err := repo.ChangeBusinessProfile(ctx, actor, tenant, key, in); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatal("idempotency payload reuse accepted")
	}
	one := int64(1)
	in.ExpectedVersion = &one
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := repo.ChangeBusinessProfile(ctx, actor, tenant, uuid.NewString(), in)
			outcomes <- err
		}()
	}
	wg.Wait()
	close(outcomes)
	passed, conflicts := 0, 0
	for err := range outcomes {
		if err == nil {
			passed++
		} else if errors.Is(err, admincommand.ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if passed != 1 || conflicts != 1 {
		t.Fatalf("concurrent CAS success=%d conflict=%d", passed, conflicts)
	}
	for _, statement := range []string{`UPDATE customer_management_commands SET purpose='classification_review' WHERE operator_subject_id=$1`, `DELETE FROM customer_management_commands WHERE operator_subject_id=$1`} {
		if _, err := db.Exec(ctx, statement, actor.Subject); err == nil {
			t.Fatal("immutable receipt edited")
		}
	}
	for _, secret := range [][]byte{[]byte("TEST_ONLY"), []byte("@invalid.test"), []byte("Enterprise Retail Shop")} {
		if bytes.Contains(first, secret) {
			t.Fatal("profile receipt contains identity/credential data")
		}
	}
}
