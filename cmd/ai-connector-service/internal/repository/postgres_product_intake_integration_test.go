package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Product intake (approved claims written from the merchant's ticked facts) on a real disposable PostgreSQL with the restricted,
// non-owner application role (scripts/test-byok-avatar-postgres.sh): RLS must hold and the grants must be enough.

func intakeProduct(t *testing.T, e byokEnv, tenant string) string {
	t.Helper()
	var id string
	if err := e.admin.QueryRow(context.Background(), `
		INSERT INTO product_catalog_items (tenant_id, name, status, language, ai_visibility) VALUES ($1, 'Áo cotton', 'active', 'vi', 'full')
		RETURNING id::text`, tenant).Scan(&id); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	return id
}

func intakeActor(t *testing.T, e byokEnv, tenant string) string {
	t.Helper()
	var id string
	if err := e.admin.QueryRow(context.Background(), `SELECT created_by::text FROM tenants WHERE id = $1`, tenant).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func intakeFacts(texts ...string) []domain.IntakeCommitFact {
	out := make([]domain.IntakeCommitFact, len(texts))
	for i, text := range texts {
		out[i] = domain.IntakeCommitFact{Type: "feature", Text: text, Origin: "extracted", Flags: []string{}}
	}
	return out
}

func countClaims(t *testing.T, e byokEnv, tenant, product string) int {
	t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), `SELECT count(*) FROM product_claims WHERE tenant_id = $1 AND product_id = $2`, tenant, product).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBYOKPostgresProductIntakeCommitRowShapeAndAudit(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	tenant := e.tenant(t)
	product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
	risky := domain.IntakeCommitFact{Type: "warranty", Text: "Bảo hành 12 tháng", Origin: "edited", Flags: []string{"edited", "guarantee"}, ConfirmedRisk: true}
	res, err := repo.CommitIntakeClaims(context.Background(), tenant, product, actor, append(intakeFacts("Vải cotton thoáng mát"), risky))
	if err != nil || len(res.Created) != 2 || res.SkippedDuplicates != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	var status, locale, source, origin, creator string
	var confirmed bool
	var flags int
	if err := e.admin.QueryRow(context.Background(), `
		SELECT status, locale, evidence->>'source', evidence->>'origin', (evidence->>'confirmed_risk')::boolean,
		       jsonb_array_length(evidence->'flags'), created_by::text
		FROM product_claims WHERE tenant_id = $1 AND product_id = $2 AND claim_text = 'Bảo hành 12 tháng'`, tenant, product).
		Scan(&status, &locale, &source, &origin, &confirmed, &flags, &creator); err != nil {
		t.Fatal(err)
	}
	if status != "approved" || locale != "vi" || source != "intake" || origin != "edited" || !confirmed || flags != 2 || creator != actor {
		t.Fatalf("claim row shape: %s %s %s %s %v %d %s", status, locale, source, origin, confirmed, flags, creator)
	}
	var fields string
	if err := e.admin.QueryRow(context.Background(), `SELECT changed_fields[1] FROM tenant_audit_events WHERE tenant_id = $1 AND action = 'product_intake.commit' AND target_id = $2`, tenant, product).Scan(&fields); err != nil || fields != "claims:2" {
		t.Fatalf("audit event missing or wrong: %q %v", fields, err)
	}
}

func TestBYOKPostgresProductIntakeIsolatesTenants(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	a, b := e.tenant(t), e.tenant(t)
	productA := intakeProduct(t, e, a)
	_, err := repo.CommitIntakeClaims(context.Background(), b, productA, intakeActor(t, e, b), intakeFacts("Thông tin của workspace khác"))
	if !errors.Is(err, domain.ErrIntakeProductNotFound) {
		t.Fatalf("another workspace must not write to the product: %v", err)
	}
	if n := countClaims(t, e, a, productA); n != 0 {
		t.Fatalf("%d claims written across workspaces", n)
	}
	if p, err := repo.IntakeProduct(context.Background(), b, productA); err != nil || p != nil {
		t.Fatalf("IntakeProduct across workspaces: %+v %v", p, err)
	}
	if p, err := repo.IntakeProduct(context.Background(), a, productA); err != nil || p == nil || p.Name != "Áo cotton" || p.PriceVND != nil {
		t.Fatalf("IntakeProduct in its own workspace (no variant yet): %+v %v", p, err)
	}
	if _, err := e.admin.Exec(context.Background(), `INSERT INTO product_variants (tenant_id, product_id, name, price_amount, currency) VALUES ($1, $2, 'Mặc định', 199000, 'VND')`, a, productA); err != nil {
		t.Fatalf("seed variant: %v", err)
	}
	if p, err := repo.IntakeProduct(context.Background(), a, productA); err != nil || p == nil || p.PriceVND == nil || *p.PriceVND != 199000 {
		t.Fatalf("IntakeProduct price: %+v %v", p, err)
	}
	res, err := repo.CommitIntakeClaims(context.Background(), a, productA, intakeActor(t, e, a), intakeFacts("Giá chỉ 150k hôm nay"))
	if err != nil || res.PriceVND == nil || *res.PriceVND != 199000 {
		t.Fatalf("commit reads the price under the lock: %+v %v", res, err)
	}
	e.exec(t, `UPDATE product_variants SET currency = 'USD' WHERE tenant_id = $1 AND product_id = $2`, a, productA)
	if p, err := repo.IntakeProduct(context.Background(), a, productA); err != nil || p == nil || p.PriceVND != nil {
		t.Fatalf("non-VND price should be omitted: %+v %v", p, err)
	}
}

func TestBYOKPostgresProductIntakeSkipsDuplicatesAndEnforcesTheCap(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	tenant := e.tenant(t)
	product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
	e.exec(t, `INSERT INTO product_claims (tenant_id, product_id, claim_type, claim_text, status, locale) VALUES ($1, $2, 'feature', 'Giao toàn quốc', 'draft', 'vi')`, tenant, product)
	res, err := repo.CommitIntakeClaims(context.Background(), tenant, product, actor, intakeFacts("giao toàn quốc.", "Đổi trả trong 7 ngày"))
	if err != nil || res.SkippedDuplicates != 1 || len(res.Created) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	// 2 claims now; fill to 40, then the 41st must be refused and write nothing.
	var fill []string
	for i := 0; i < 38; i++ {
		fill = append(fill, fmt.Sprintf("Thông tin bổ sung số %d", i))
	}
	if _, err := repo.CommitIntakeClaims(context.Background(), tenant, product, actor, intakeFacts(fill...)); err != nil {
		t.Fatalf("reaching exactly 40 claims must work: %v", err)
	}
	_, err = repo.CommitIntakeClaims(context.Background(), tenant, product, actor, intakeFacts("Thông tin thứ bốn mươi mốt"))
	if !errors.Is(err, domain.ErrIntakeTooManyClaims) || countClaims(t, e, tenant, product) != 40 {
		t.Fatalf("the 41st claim must be refused with nothing written: %v (%d rows)", err, countClaims(t, e, tenant, product))
	}
}

// freezeIntakeProduct puts the product in a stream session whose runtime session has the given status and age, the way a
// running session freezes its products (ai-host-service productInUse).
func freezeIntakeProduct(t *testing.T, e byokEnv, tenant, product, status, age string) {
	t.Helper()
	host, config, stream, generation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	e.exec(t, `INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	e.exec(t, `INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	e.exec(t, `INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, 'intake', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, tenant, host, config)
	e.exec(t, `INSERT INTO stream_session_products (tenant_id, session_id, product_id) VALUES ($1, $2, $3)`, tenant, stream, product)
	e.exec(t, `INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata, updated_at)
		VALUES ($1, $2, $3, $4, $5, $7, repeat('a', 64), $8, jsonb_build_object('execution_contract', 'p0.execution.v1', 'execution_generation', $6::text), now() - $9::interval)`,
		tenant, stream, host, config, "rt-"+stream, generation, "k-"+stream, status, age)
}

func TestBYOKPostgresProductIntakeFrozenProductIsRefused(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	for _, status := range []string{"active", "starting", "stopping"} {
		tenant := e.tenant(t)
		product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
		freezeIntakeProduct(t, e, tenant, product, status, "0 minutes")
		_, err := repo.CommitIntakeClaims(context.Background(), tenant, product, actor, intakeFacts("Thông tin không được ghi"))
		if !errors.Is(err, domain.ErrIntakeProductInUse) || countClaims(t, e, tenant, product) != 0 {
			t.Fatalf("a %s runtime session must freeze the product and nothing may be written: %v (%d rows)", status, err, countClaims(t, e, tenant, product))
		}
	}
	// A start that has not moved for 20 minutes is treated as crashed (15-minute rule) and does not freeze the product.
	tenant := e.tenant(t)
	product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
	freezeIntakeProduct(t, e, tenant, product, "starting", "20 minutes")
	if _, err := repo.CommitIntakeClaims(context.Background(), tenant, product, actor, intakeFacts("Thông tin được ghi")); err != nil {
		t.Fatalf("a stale starting session must not freeze the product: %v", err)
	}
}

// commitTwice runs two commits at the same moment on the same product and returns both outcomes.
func commitTwice(repo domain.ProductIntakeRepository, tenant, product, actor string, a, b []domain.IntakeCommitFact) (ra, rb *domain.IntakeCommitResult, ea, eb error) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		ra, ea = repo.CommitIntakeClaims(context.Background(), tenant, product, actor, a)
	}()
	go func() {
		defer wg.Done()
		<-start
		rb, eb = repo.CommitIntakeClaims(context.Background(), tenant, product, actor, b)
	}()
	close(start)
	wg.Wait()
	return
}

func TestBYOKPostgresProductIntakeConcurrentCommitsRespectTheCap(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	tenant := e.tenant(t)
	product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
	e.exec(t, `INSERT INTO product_claims (tenant_id, product_id, claim_type, claim_text, status, locale)
		SELECT $1, $2, 'feature', 'Thông tin có sẵn số ' || g, 'approved', 'vi' FROM generate_series(1, 38) g`, tenant, product)
	_, _, ea, eb := commitTwice(repo, tenant, product, actor, intakeFacts("Thông tin mới A một", "Thông tin mới A hai"), intakeFacts("Thông tin mới B một", "Thông tin mới B hai"))
	succeeded := 0
	refused := 0
	for _, err := range []error{ea, eb} {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, domain.ErrIntakeTooManyClaims):
			refused++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 || countClaims(t, e, tenant, product) != 40 {
		t.Fatalf("exactly one commit may take the last two slots: ok=%d refused=%d rows=%d", succeeded, refused, countClaims(t, e, tenant, product))
	}
}

func TestBYOKPostgresProductIntakeConcurrentIdenticalFactsMakeOneRow(t *testing.T) {
	e := byokSetup(t)
	repo := NewPostgresProductIntakeRepository(e.app)
	tenant := e.tenant(t)
	product, actor := intakeProduct(t, e, tenant), intakeActor(t, e, tenant)
	ra, rb, ea, eb := commitTwice(repo, tenant, product, actor, intakeFacts("Giao hàng toàn quốc"), intakeFacts("giao hàng toàn quốc."))
	if ea != nil || eb != nil {
		t.Fatalf("both commits must succeed: %v %v", ea, eb)
	}
	if created := len(ra.Created) + len(rb.Created); created != 1 || ra.SkippedDuplicates+rb.SkippedDuplicates != 1 || countClaims(t, e, tenant, product) != 1 {
		t.Fatalf("dedupe under the product lock must leave one row: created=%d skipped=%d rows=%d", len(ra.Created)+len(rb.Created), ra.SkippedDuplicates+rb.SkippedDuplicates, countClaims(t, e, tenant, product))
	}
}

// No database needed: a lock timeout (55P03) or statement timeout (57014) is a retryable "busy", anything else stays as it is.
func TestBYOKPostgresProductIntakeBusyMapsLockAndStatementTimeouts(t *testing.T) {
	for _, code := range []string{"55P03", "57014"} {
		if !errors.Is(busyIntake(&pgconn.PgError{Code: code}), domain.ErrIntakeBusy) {
			t.Fatalf("pg code %s must map to ErrIntakeBusy", code)
		}
	}
	other := errors.New("boom")
	if busyIntake(other) != other || busyIntake(&pgconn.PgError{Code: "23505"}) == nil || errors.Is(busyIntake(&pgconn.PgError{Code: "23505"}), domain.ErrIntakeBusy) {
		t.Fatal("other errors must pass through unchanged")
	}
	if busyIntake(nil) != nil {
		t.Fatal("nil stays nil")
	}
}
