package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"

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
	if ok, err := repo.ProductExists(context.Background(), b, productA); err != nil || ok {
		t.Fatalf("ProductExists across workspaces: %v %v", ok, err)
	}
	if ok, err := repo.ProductExists(context.Background(), a, productA); err != nil || !ok {
		t.Fatalf("ProductExists in its own workspace: %v %v", ok, err)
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
