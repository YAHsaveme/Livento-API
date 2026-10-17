package repository

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

// Real-PostgreSQL suite for the business profile and the tenant audit trail. It needs a disposable database with
// every migration applied (scripts/test-m2-postgres.sh); it is skipped otherwise and that script refuses skips.
type profileEnv struct {
	db     *pgxpool.Pool
	repo   domain.TenantRepository
	user   string
	tenant string
}

func newProfileEnv(t *testing.T) *profileEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M2_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LIVENTO_M2_TEST_DATABASE_URL is not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	e := &profileEnv{db: db, repo: NewPostgresTenantRepository(db), tenant: uuid.NewString()}
	if err := db.QueryRow(context.Background(), `INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`, e.tenant+"@example.com").Scan(&e.user); err != nil {
		t.Fatal(err)
	}
	e.newTenant(t, e.tenant)
	return e
}

func (e *profileEnv) newTenant(t *testing.T, id string) {
	t.Helper()
	if _, err := e.db.Exec(context.Background(), `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, id, "t-"+id, e.user); err != nil {
		t.Fatal(err)
	}
}

func (e *profileEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func profileOf(tenant, user, name, phone string) *domain.TenantProfile {
	return &domain.TenantProfile{TenantID: tenant, LegalName: name, Phone: phone, UpdatedBy: user}
}

func TestProfileSaveWritesOneAuditEventNamingOnlyChangedFields(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	if got, err := e.repo.GetProfile(ctx, e.tenant); err != nil || got != nil {
		t.Fatalf("an unsaved profile is nil, not an error: %v %v", got, err)
	}
	if _, err := e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "Livento", "0901234567")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "Livento", "0901234567")); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id=$1 AND action='profile.update'`, e.tenant); n != 1 {
		t.Fatalf("saving the same values again writes no event, events = %d", n)
	}
	saved, err := e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "Livento Co", "0901234567"))
	if err != nil || saved.LegalName != "Livento Co" {
		t.Fatalf("%+v %v", saved, err)
	}
	events, err := e.repo.ListAuditEvents(ctx, e.tenant, 10, "")
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %d %v", len(events), err)
	}
	if got := strings.Join(events[0].ChangedFields, ","); got != "legal_name" {
		t.Fatalf("the newest event names only the changed field, got %q", got)
	}
	if events[0].ActorUserID != e.user {
		t.Fatal("the actor is recorded")
	}
}

func TestProfileAndAuditAreIsolatedPerTenant(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	other := uuid.NewString()
	e.newTenant(t, other)
	if _, err := e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "A Co", "0901234567")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.SaveProfileAudited(ctx, profileOf(other, e.user, "B Co", "0907654321")); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.repo.GetProfile(ctx, other); got.LegalName != "B Co" {
		t.Fatalf("tenant B reads its own profile, got %q", got.LegalName)
	}
	a, _ := e.repo.ListAuditEvents(ctx, e.tenant, 10, "")
	b, _ := e.repo.ListAuditEvents(ctx, other, 10, "")
	if len(a) != 1 || len(b) != 1 || a[0].ID == b[0].ID {
		t.Fatalf("each tenant sees only its own trail: %d %d", len(a), len(b))
	}
	// a cursor that belongs to another tenant must not leak or page anything
	if page, err := e.repo.ListAuditEvents(ctx, e.tenant, 10, b[0].ID); err != nil || len(page) != 0 {
		t.Fatalf("a foreign cursor yields an empty page: %d %v", len(page), err)
	}
}

func TestAuditTrailIsAppendOnlyAndPages(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := e.repo.RecordAudit(ctx, &domain.AuditEvent{TenantID: e.tenant, ActorUserID: e.user, Action: "member.add", TargetType: "user", TargetID: "u", ChangedFields: []string{"role"}}); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := e.repo.ListAuditEvents(ctx, e.tenant, 2, "")
	second, _ := e.repo.ListAuditEvents(ctx, e.tenant, 2, first[len(first)-1].ID)
	third, _ := e.repo.ListAuditEvents(ctx, e.tenant, 2, second[len(second)-1].ID)
	seen := map[string]bool{}
	for _, page := range [][]*domain.AuditEvent{first, second, third} {
		for _, ev := range page {
			if seen[ev.ID] {
				t.Fatalf("event %s appears twice across pages", ev.ID)
			}
			seen[ev.ID] = true
		}
	}
	if len(first) != 2 || len(second) != 2 || len(third) != 1 || len(seen) != 5 {
		t.Fatalf("paging: %d %d %d", len(first), len(second), len(third))
	}
	if _, err := e.db.Exec(ctx, `UPDATE tenant_audit_events SET action = 'member.remove' WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("an audit event must not be updatable")
	}
	if _, err := e.db.Exec(ctx, `DELETE FROM tenant_audit_events WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("an audit event must not be deletable")
	}
	if _, err := e.db.Exec(ctx, `TRUNCATE tenant_audit_events`); err == nil {
		t.Fatal("the audit trail must not be truncatable")
	}
	if err := e.repo.RecordAudit(ctx, &domain.AuditEvent{TenantID: e.tenant, Action: "NOT-VALID"}); err == nil {
		t.Fatal("an action must follow the naming rule")
	}
}

func TestProfileSaveIsAtomicWithItsAuditEvent(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	if _, err := e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "Livento", "0901234567")); err != nil {
		t.Fatal(err)
	}
	tooLong := profileOf(e.tenant, e.user, strings.Repeat("x", 201), "0901234567") // violates VARCHAR(200)
	if _, err := e.repo.SaveProfileAudited(ctx, tooLong); err == nil {
		t.Fatal("the database must reject an oversized name")
	}
	if got, _ := e.repo.GetProfile(ctx, e.tenant); got.LegalName != "Livento" {
		t.Fatal("a failed save changes nothing")
	}
	if n := e.count(t, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id=$1`, e.tenant); n != 1 {
		t.Fatalf("a failed save leaves no event, events = %d", n)
	}
}

func TestConcurrentProfileSavesKeepOneRowAndOneEventPerRealChange(t *testing.T) {
	e := newProfileEnv(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.repo.SaveProfileAudited(ctx, profileOf(e.tenant, e.user, "Same Name", "0901234567"))
		}()
	}
	wg.Wait()
	if n := e.count(t, `SELECT count(*) FROM tenant_profiles WHERE tenant_id=$1`, e.tenant); n != 1 {
		t.Fatalf("profile rows = %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id=$1 AND action='profile.update'`, e.tenant); n != 1 {
		t.Fatalf("eight identical concurrent saves are one change, events = %d", n)
	}
}
