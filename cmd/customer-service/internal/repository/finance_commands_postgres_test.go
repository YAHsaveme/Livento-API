package repository

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Real-Postgres suite for the OC3 maker-checker claims, evidence, classification and review resolution (ADR-003/004/
// 006/009). Same switch as the M3 suite. Every value is synthetic.

func actor(name string) domain.FinanceActor {
	return domain.FinanceActor{Subject: name + "-" + uuid.NewString()[:8], Session: uuid.NewString()}
}

func (e *settleEnv) evidence(a domain.FinanceActor, label string) domain.EvidenceDocument {
	e.t.Helper()
	doc, err := e.repo.UploadEvidence(context.Background(), a, domain.EvidenceUpload{Kind: "bank_statement", MediaType: "application/pdf",
		OriginalFilename: "statement-" + label + ".pdf", Content: []byte("%PDF-1.4 TEST STATEMENT " + label + " " + uuid.NewString())}, 10)
	if err != nil {
		e.t.Fatal(err)
	}
	return doc
}

func claimInput(o *domain.PaymentOrder, kind string, amount int64, doc domain.EvidenceDocument, at time.Time) domain.ManualClaimInput {
	return domain.ManualClaimInput{Kind: kind, OrderID: o.ID, AmountVND: amount, BankEffectiveAt: at, BankReference: "BANK-TEST-" + uuid.NewString()[:10],
		BeneficiaryAccount: "TEST-000011112222", CounterpartyName: "TEST COMPANY LTD", CounterpartyAccount: "TEST-0000555566",
		CounterpartyBank: "TEST BANK", EvidenceDocumentID: doc.ID, Note: "synthetic test claim"}
}

func hashOf(in domain.ManualClaimInput) []byte {
	sum := sha256.Sum256([]byte(in.Kind + in.OrderID + in.BankReference))
	return sum[:]
}

func TestManualSettlementNeedsEvidenceAndASecondOperator(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("fin-claim", 499_000, intp(55))
	o := e.order(plan, "bank_transfer", "LVTBT-"+uuid.NewString()[:10], 499_000, 55, time.Now().Add(-48*time.Hour))
	maker, checker := actor("maker"), actor("checker")
	doc := e.evidence(maker, "claim")
	bankAt := time.Now().Add(-26 * time.Hour).Truncate(time.Second)
	in := claimInput(o, "settlement", 499_000, doc, bankAt)
	key := uuid.NewString()

	claim, replayed, err := e.repo.ProposeClaim(ctx, maker, key, hashOf(in), in)
	if err != nil || replayed || claim.State != "proposed" || claim.BeneficiaryAccountLast4 != "2222" || claim.CounterpartyAccountLast4 != "5566" {
		t.Fatalf("proposal: %+v %v %v", claim, replayed, err)
	}
	again, replayed, err := e.repo.ProposeClaim(ctx, maker, key, hashOf(in), in)
	if err != nil || !replayed || again.ID != claim.ID {
		t.Fatalf("the same request with the same key is a replay: %+v %v", again, err)
	}
	other := in
	other.BankReference = "BANK-TEST-OTHER-" + uuid.NewString()[:6]
	if _, _, err := e.repo.ProposeClaim(ctx, maker, key, hashOf(other), other); !errors.Is(err, domain.ErrClaimIdempotency) {
		t.Fatalf("a different request under the same key is refused: %v", err)
	}
	if _, err := e.repo.ApproveClaim(ctx, maker, claim.ID); !errors.Is(err, domain.ErrClaimSameOperator) {
		t.Fatalf("the proposer cannot approve: %v", err)
	}
	approved, err := e.repo.ApproveClaim(ctx, checker, claim.ID)
	if err != nil || approved.State != "approved" || approved.DecidedBy != checker.Subject || approved.MovementID == "" {
		t.Fatalf("a second operator approves: %+v %v", approved, err)
	}
	replay, err := e.repo.ApproveClaim(ctx, checker, claim.ID)
	if err != nil || replay.MovementID != approved.MovementID {
		t.Fatalf("a repeated approval is a replay: %+v %v", replay, err)
	}

	var status, provenance, source, recordedBy, approvedBy string
	var effective time.Time
	if err := e.pool.QueryRow(ctx, `SELECT o.status, m.provenance, m.effective_at_source, m.recorded_by, m.approved_by, m.effective_at
		FROM payment_orders o JOIN finance_money_movements m ON m.order_id = o.id AND m.kind = 'settlement' WHERE o.id = $1`, o.ID).
		Scan(&status, &provenance, &source, &recordedBy, &approvedBy, &effective); err != nil {
		t.Fatal(err)
	}
	if status != domain.PaymentPaid || provenance != domain.ProvenanceBankStatement || source != domain.EffectiveBankStatement ||
		recordedBy != maker.Subject || approvedBy != checker.Subject || !effective.Equal(bankAt) {
		t.Fatalf("the movement carries the bank time and both operators: %s %s %s %s %s %s", status, provenance, source, recordedBy, approvedBy, effective)
	}
	if rs := e.receipts(o.ID); len(rs) != 1 {
		t.Fatalf("an approved bank-statement settlement gets its receipt intent: %+v", rs)
	}
	var trail int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_order_events WHERE order_id = $1 AND event IN ('claim_proposed', 'settled')`, o.ID).Scan(&trail); err != nil || trail != 2 {
		t.Fatalf("the money trail records proposal and settlement: %d %v", trail, err)
	}
}

func TestAClaimCannotSettleAnOrderThatWasSettledMeanwhile(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("fin-claim-race", 249_000, nil)
	o := e.order(plan, "payos", "930"+uuid.NewString()[:6], 249_000, 0, time.Now())
	maker, checker := actor("maker"), actor("checker")
	in := claimInput(o, "settlement", 249_000, e.evidence(maker, "race"), time.Now().Add(-time.Hour))
	claim, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(in), in)
	if err != nil {
		t.Fatal(err)
	}
	e.apply(cb(o, "fin-claim-race-payos", 0)) // the customer's PayOS payment lands first
	rejected, err := e.repo.ApproveClaim(ctx, checker, claim.ID)
	var state *domain.ClaimStateError
	if !errors.As(err, &state) || state.Code != "ORDER_ALREADY_SETTLED" || rejected.State != "rejected" {
		t.Fatalf("the claim is rejected automatically: %+v %v", rejected, err)
	}
	if e.reviewKinds(o.ID)["claim_conflict"] != 1 || len(e.movements(o.ID)) != 1 {
		t.Fatal("one settlement only, and the conflict is queued for review (possible double payment)")
	}
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(in), in); !errors.As(err, &state) {
		t.Fatalf("a settled order takes no new settlement claim: %v", err)
	}
}

func TestClaimPreconditions(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("fin-claim-pre", 147_000, nil)
	o := e.order(plan, "bank_transfer", "LVTBT-"+uuid.NewString()[:10], 147_000, 0, time.Now())
	maker := actor("maker")
	doc := e.evidence(maker, "pre")
	var state *domain.ClaimStateError
	wrong := claimInput(o, "settlement", 140_000, doc, time.Now())
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(wrong), wrong); !errors.As(err, &state) || state.Code != "AMOUNT_MISMATCH" {
		t.Fatalf("the bank amount must equal the order amount: %v", err)
	}
	missing := claimInput(o, "settlement", 147_000, domain.EvidenceDocument{ID: uuid.NewString()}, time.Now())
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(missing), missing); !errors.As(err, &state) || state.Code != "EVIDENCE_NOT_FOUND" {
		t.Fatalf("a claim needs stored bank evidence: %v", err)
	}
	first := claimInput(o, "settlement", 147_000, doc, time.Now())
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(first), first); err != nil {
		t.Fatal(err)
	}
	reuse := first
	reuse.OrderID = e.order(plan, "bank_transfer", "LVTBT-"+uuid.NewString()[:10], 147_000, 0, time.Now()).ID
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(reuse), reuse); !errors.As(err, &state) || state.Code != "REFERENCE_ALREADY_USED" {
		t.Fatalf("one bank transaction backs one claim: %v", err)
	}
}

func TestCashRefundsNeedARefundRecordEvidenceAndStayWithinTheSettlement(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("fin-refund", 499_000, nil)
	o := e.order(plan, "payos", "931"+uuid.NewString()[:6], 499_000, 0, time.Now().Add(-time.Hour))
	e.apply(cb(o, "fin-refund-pay", 0))
	maker, checker := actor("maker"), actor("checker")
	doc := e.evidence(maker, "refund")
	var state *domain.ClaimStateError
	early := claimInput(o, "refund", 300_000, doc, time.Now())
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(early), early); !errors.As(err, &state) || state.Code != "REFUND_RECORD_REQUIRED" {
		t.Fatalf("a cash refund needs the operator's refund record first: %v", err)
	}
	if _, _, err := e.repo.AdminBeginRefund(ctx, domain.OrderRefundInput{OrderID: o.ID, AmountVND: 499_000, Reason: "customer request (test)", Operator: maker.Subject}); err != nil {
		t.Fatal(err)
	}
	part := claimInput(o, "refund", 300_000, doc, time.Now())
	claim, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(part), part)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.ApproveClaim(ctx, checker, claim.ID); err != nil {
		t.Fatal(err)
	}
	over := claimInput(o, "refund", 250_000, doc, time.Now())
	if _, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(over), over); !errors.As(err, &state) || state.Code != "REFUND_EXCEEDS_SETTLEMENT" {
		t.Fatalf("refunds never exceed the settlement: %v", err)
	}
	rest := claimInput(o, "refund", 199_000, doc, time.Now())
	claim2, _, err := e.repo.ProposeClaim(ctx, maker, uuid.NewString(), hashOf(rest), rest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.ApproveClaim(ctx, checker, claim2.ID); err != nil {
		t.Fatal(err)
	}
	var refunded int64
	var notices int
	if err := e.pool.QueryRow(ctx, `SELECT COALESCE(sum(amount_vnd), 0) FROM finance_money_movements WHERE order_id = $1 AND kind = 'refund'`, o.ID).Scan(&refunded); err != nil || refunded != 499_000 {
		t.Fatalf("two partial cash refunds total the settlement: %d %v", refunded, err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_receipts WHERE order_id = $1 AND kind = 'refund_notice' AND related_receipt_id IS NOT NULL`, o.ID).Scan(&notices); err != nil || notices != 2 {
		t.Fatalf("each cash refund gets a notice that refers to the original receipt: %d %v", notices, err)
	}
	var original int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_receipts WHERE order_id = $1 AND kind = 'payment_receipt'`, o.ID).Scan(&original); err != nil || original != 1 {
		t.Fatalf("the original receipt is untouched: %d %v", original, err)
	}
}

func TestEvidenceIsContentAddressedAndEveryReadIsLogged(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	a := actor("uploader")
	content := []byte("%PDF-1.4 TEST " + uuid.NewString())
	up := domain.EvidenceUpload{Kind: "bank_transfer_screenshot", MediaType: "application/pdf", OriginalFilename: "transfer-test.pdf", Content: content}
	first, err := e.repo.UploadEvidence(ctx, a, up, 10)
	if err != nil || first.Duplicate {
		t.Fatal(first, err)
	}
	second, err := e.repo.UploadEvidence(ctx, a, up, 10)
	if err != nil || !second.Duplicate || second.ID != first.ID {
		t.Fatalf("the same bytes are the same document: %+v %v", second, err)
	}
	if want := time.Now().AddDate(10, 0, 0).Format("2006"); first.RetentionUntil[:4] != want {
		t.Fatalf("retained for ten years by default: %s", first.RetentionUntil)
	}
	reader := actor("reader")
	got, err := e.repo.ReadEvidence(ctx, reader, first.ID)
	if err != nil || string(got.Content) != string(content) {
		t.Fatalf("read returns the original bytes: %v", err)
	}
	var reads int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM finance_evidence_access_events WHERE document_id = $1 AND action = 'downloaded' AND actor = $2`, first.ID, reader.Subject).Scan(&reads); err != nil || reads != 1 {
		t.Fatalf("every read is logged: %d %v", reads, err)
	}
	if _, err := e.repo.ReadEvidence(ctx, reader, uuid.NewString()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown document: %v", err)
	}
}

func TestTenantClassificationIsVersionedAndReviewResolutionIsFinal(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	a := actor("classifier")
	v, err := e.repo.SetTenantClassification(ctx, a, e.tenant, "test", "synthetic test workspace", 0)
	if err != nil || v != 1 {
		t.Fatalf("create: %d %v", v, err)
	}
	var state *domain.ClaimStateError
	if _, err := e.repo.SetTenantClassification(ctx, a, e.tenant, "internal", "stale writer", 0); !errors.As(err, &state) {
		t.Fatalf("a second create is a conflict: %v", err)
	}
	if v, err = e.repo.SetTenantClassification(ctx, a, e.tenant, "customer", "verified real customer (test)", 1); err != nil || v != 2 {
		t.Fatalf("update with the current version: %d %v", v, err)
	}
	var history int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM finance_tenant_classification_history WHERE tenant_id = $1`, e.tenant).Scan(&history); err != nil || history != 2 {
		t.Fatalf("every change is in the history: %d %v", history, err)
	}

	if err := e.repo.RecordReviewItem(ctx, "unknown_order", "unknown_order:test:"+uuid.NewString(), "payos", "999000001", "FT-TEST-X", 10_000, map[string]any{"reason": "test"}); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := e.pool.QueryRow(ctx, `SELECT id::text FROM finance_review_items WHERE provider_order_id = '999000001' ORDER BY observed_at DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.ResolveReviewItem(ctx, a, id, "confirmed provider registration probe (test)"); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.ResolveReviewItem(ctx, a, id, "again"); !errors.As(err, &state) || state.Code != "REVIEW_ITEM_ALREADY_RESOLVED" {
		t.Fatalf("a resolution is final: %v", err)
	}
}
