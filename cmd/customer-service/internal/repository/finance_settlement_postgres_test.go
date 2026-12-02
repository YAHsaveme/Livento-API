package repository

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Real-Postgres suite for the OC3 settlement evidence (migration 000121, ADR-001/004/005). Same database and switch as
// the M3 suite (LIVENTO_M3_TEST_DATABASE_URL). All data is synthetic.

type movementRow struct {
	ID, Provenance, Source, Channel, Match string
	Raw, Reference, BenLast4, PayerName    *string
	EffectiveAt                            time.Time
	Amount                                 int64
}

func (e *settleEnv) movements(orderID string) []movementRow {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `
		SELECT id::text, provenance, effective_at_source, channel, beneficiary_match, effective_at_raw, external_reference,
		       beneficiary_account_last4, counterparty_name, effective_at, amount_vnd
		FROM finance_money_movements WHERE order_id = $1 AND kind = 'settlement'`, orderID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []movementRow
	for rows.Next() {
		var m movementRow
		if err := rows.Scan(&m.ID, &m.Provenance, &m.Source, &m.Channel, &m.Match, &m.Raw, &m.Reference, &m.BenLast4, &m.PayerName, &m.EffectiveAt, &m.Amount); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

type receiptRow struct {
	ID, Number, Status, MovementID string
	Snapshot                       map[string]any
}

func (e *settleEnv) receipts(orderID string) []receiptRow {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id::text, receipt_number, status, movement_id::text, snapshot FROM payment_receipts WHERE order_id = $1 ORDER BY created_at`, orderID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []receiptRow
	for rows.Next() {
		var r receiptRow
		var raw []byte
		if err := rows.Scan(&r.ID, &r.Number, &r.Status, &r.MovementID, &raw); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &r.Snapshot); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func (e *settleEnv) reviewKinds(orderID string) map[string]int {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT kind, count(*) FROM finance_review_items WHERE order_id = $1 GROUP BY kind`, orderID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			e.t.Fatal(err)
		}
		out[k] = n
	}
	return out
}

func signedEvidence(at time.Time, match string) domain.SettlementEvidence {
	raw := at.In(time.FixedZone("ICT", 7*3600)).Format("2006-01-02 15:04:05")
	return domain.SettlementEvidence{Provenance: domain.ProvenancePayOSWebhook, EffectiveAt: domain.ParseBankLocalTime(raw), EffectiveAtRaw: raw,
		BeneficiaryAccount: "TEST-000011112222", BeneficiaryMatch: match, CounterpartyName: "TEST PAYER", CounterpartyAccount: "TEST-0000999988",
		CounterpartyBank: "TEST BANK"}
}

var receiptNumberRE = regexp.MustCompile(`^LVT-RC-[0-9]{4}-[0-9]{6}$`)

func TestSettlementWritesOneMovementWithSignedBankEvidenceAndOneReceiptIntent(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-evidence", 499_000, intp(55))
	o := e.order(plan, "payos", "910"+uuid.NewString()[:6], 499_000, 55, time.Now().Add(-time.Hour))
	paidAt := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	c := cb(o, "fin-ev-1", 0)
	c.Evidence = signedEvidence(paidAt, domain.BeneficiaryMatched)
	if r := e.apply(c); !r.Settled {
		t.Fatalf("the signed success settles: %+v", r)
	}
	// Replays and later events change nothing.
	e.apply(c)
	e.apply(cb(o, "fin-ev-2-late-failure", 1))

	ms := e.movements(o.ID)
	if len(ms) != 1 {
		t.Fatalf("exactly one settlement movement, got %d", len(ms))
	}
	m := ms[0]
	if m.Provenance != domain.ProvenancePayOSWebhook || m.Source != domain.EffectiveProviderSigned || m.Channel != "payos" ||
		m.Match != domain.BeneficiaryMatched || !m.EffectiveAt.Equal(paidAt) || m.Amount != 499_000 {
		t.Fatalf("movement facts: %+v (want effective %s)", m, paidAt)
	}
	if m.BenLast4 == nil || *m.BenLast4 != "2222" || m.PayerName == nil || *m.PayerName != "TEST PAYER" || m.Reference == nil || *m.Reference != "txn-fin-ev-1" {
		t.Fatalf("only the last four account characters and the payer as printed are kept: %+v", m)
	}
	rs := e.receipts(o.ID)
	if len(rs) != 1 || rs[0].Status != "pending_render" || rs[0].MovementID != m.ID || !receiptNumberRE.MatchString(rs[0].Number) {
		t.Fatalf("one pending receipt intent per settlement: %+v", rs)
	}
	payment, _ := rs[0].Snapshot["payment"].(map[string]any)
	order, _ := rs[0].Snapshot["order"].(map[string]any)
	if payment["amount_vnd"] != float64(499_000) || payment["provenance"] != domain.ProvenancePayOSWebhook || order["live_minutes"] != float64(55) ||
		rs[0].Snapshot["document"] != domain.ReceiptKindPayment || rs[0].Snapshot["statement"] == "" {
		t.Fatalf("the receipt snapshot freezes order, payment and the not-an-invoice statement: %v", rs[0].Snapshot)
	}
	if want := paidAt.In(time.FixedZone("ICT", 7*3600)).Format("2006-01-02T15:04:05") + "+07:00"; payment["effective_at"] != want {
		t.Fatalf("the receipt shows the bank time in Vietnam: %v want %s", payment["effective_at"], want)
	}
}

func TestSettlementWithoutProviderTimeRecordsTheRecordingTimeAndSaysSo(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-fallback", 120_000, nil)
	o := e.order(plan, "payos", "911"+uuid.NewString()[:6], 120_000, 0, time.Now())
	e.apply(cb(o, "fin-fb-1", 0))
	ms := e.movements(o.ID)
	if len(ms) != 1 || ms[0].Source != domain.EffectiveRecordedAt || ms[0].Match != domain.BeneficiaryUnknown || ms[0].Raw != nil {
		t.Fatalf("no provider time: recorded-at fallback, beneficiary unknown: %+v", ms)
	}
}

func TestASignedSuccessWithAnotherAmountIsRefusedButKeptForReview(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-mismatch", 250_000, nil)
	o := e.order(plan, "payos", "912"+uuid.NewString()[:6], 250_000, 0, time.Now())
	c := cb(o, "fin-mm-1", 0)
	c.AmountVND = 25_000
	for i := 0; i < 2; i++ { // a provider retry must not duplicate the review item
		if _, err := e.repo.ApplyPaymentCallback(context.Background(), c); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("a wrong amount never settles: %v", err)
		}
	}
	if got := e.reviewKinds(o.ID); got["amount_mismatch"] != 1 {
		t.Fatalf("the signed movement is kept for review exactly once: %v", got)
	}
	if len(e.movements(o.ID)) != 0 {
		t.Fatal("no movement for a refused callback")
	}
}

func TestAnotherSuccessfulPaymentForASettledOrderOpensADuplicateReview(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-dup", 99_000, nil)
	o := e.order(plan, "payos", "913"+uuid.NewString()[:6], 99_000, 0, time.Now())
	e.apply(cb(o, "fin-dup-a", 0))
	if r := e.apply(cb(o, "fin-dup-b", 0)); r.Settled {
		t.Fatal("an order settles once")
	}
	if got := e.reviewKinds(o.ID); got["duplicate_payment"] != 1 {
		t.Fatalf("money arriving twice is flagged: %v", got)
	}
	// The reconciliation path reporting the SAME bank reference is not a duplicate.
	same := cb(o, "fin-dup-c", 0)
	same.ProviderTransactionID = "txn-fin-dup-a"
	e.apply(same)
	if got := e.reviewKinds(o.ID); got["duplicate_payment"] != 1 {
		t.Fatalf("the same bank transaction reported twice is not a duplicate payment: %v", got)
	}
}

func TestABankReferenceAlreadySettledElsewhereIsRecordedWithoutItAndFlagged(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-ref", 49_000, nil)
	first := e.order(plan, "payos", "914"+uuid.NewString()[:6], 49_000, 0, time.Now())
	second := e.order(plan, "payos", "915"+uuid.NewString()[:6], 49_000, 0, time.Now())
	shared := "FT-TEST-" + uuid.NewString()[:8]
	c1 := cb(first, "fin-ref-1", 0)
	c1.ProviderTransactionID = shared
	c2 := cb(second, "fin-ref-2", 0)
	c2.ProviderTransactionID = shared
	e.apply(c1)
	if r := e.apply(c2); !r.Settled {
		t.Fatal("the provider confirmed the second payment link: it settles")
	}
	m2 := e.movements(second.ID)
	if len(m2) != 1 || m2[0].Reference != nil {
		t.Fatalf("the conflicting reference is not attributed twice: %+v", m2)
	}
	if got := e.reviewKinds(second.ID); got["reference_conflict"] != 1 {
		t.Fatalf("the conflict is flagged: %v", got)
	}
}

func TestBeneficiaryMismatchAndTimeAnomalySettleButOpenReviews(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-anomaly", 147_000, nil)
	o := e.order(plan, "payos", "916"+uuid.NewString()[:6], 147_000, 0, time.Now())
	c := cb(o, "fin-an-1", 0)
	c.Evidence = signedEvidence(time.Now().Add(-72*time.Hour), domain.BeneficiaryMismatched)
	if r := e.apply(c); !r.Settled {
		t.Fatal("the customer paid the merchant: settlement is not refused")
	}
	got := e.reviewKinds(o.ID)
	if got["beneficiary_mismatch"] != 1 || got["effective_time_anomaly"] != 1 {
		t.Fatalf("both anomalies are flagged: %v", got)
	}
}

func TestConcurrentCallbacksWriteExactlyOneMovementAndOneReceipt(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-race", 419_000, intp(55))
	o := e.order(plan, "payos", "917"+uuid.NewString()[:6], 419_000, 55, time.Now())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := cb(o, "fin-race-"+strconv.Itoa(i), 0)
			c.ProviderTransactionID = "txn-fin-race-shared"
			if _, err := e.repo.ApplyPaymentCallback(context.Background(), c); err != nil {
				t.Errorf("callback %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if n := len(e.movements(o.ID)); n != 1 {
		t.Fatalf("one movement under concurrency, got %d", n)
	}
	if n := len(e.receipts(o.ID)); n != 1 {
		t.Fatalf("one receipt intent under concurrency, got %d", n)
	}
}

func TestReceiptNumbersStayGaplessAcrossConcurrentSettlements(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-numbers", 50_000, nil)
	var orders []*domain.PaymentOrder
	for i := 0; i < 6; i++ {
		orders = append(orders, e.order(plan, "payos", "918"+uuid.NewString()[:6], 50_000, 0, time.Now()))
	}
	var wg sync.WaitGroup
	for i, o := range orders {
		wg.Add(1)
		go func(i int, o *domain.PaymentOrder) {
			defer wg.Done()
			if _, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, "fin-num-"+strconv.Itoa(i), 0)); err != nil {
				t.Errorf("settle %d: %v", i, err)
			}
		}(i, o)
	}
	wg.Wait()
	var numbers []int
	for _, o := range orders {
		rs := e.receipts(o.ID)
		if len(rs) != 1 {
			t.Fatalf("order %s: %d receipts", o.ID, len(rs))
		}
		n, err := strconv.Atoi(rs[0].Number[len(rs[0].Number)-6:])
		if err != nil {
			t.Fatal(err)
		}
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	for i := 1; i < len(numbers); i++ {
		if numbers[i] != numbers[i-1]+1 {
			t.Fatalf("receipt numbers of concurrent settlements are consecutive: %v", numbers)
		}
	}
}

func TestAnOrderCannotBecomeSettledWithoutItsMovement(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-guard", 60_000, nil)
	o := e.order(plan, "payos", "919"+uuid.NewString()[:6], 60_000, 0, time.Now())
	_, err := e.pool.Exec(context.Background(), `UPDATE payment_orders SET status = 'paid', paid_at = now(), settled_at = now() WHERE id = $1`, o.ID)
	if err == nil {
		t.Fatal("the database refuses a settlement without its movement")
	}
	var settled *time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT settled_at FROM payment_orders WHERE id = $1`, o.ID).Scan(&settled); err != nil || settled != nil {
		t.Fatalf("the order stays unsettled: %v %v", settled, err)
	}
}

func TestPaymentForAnOperatorCancelledOrderIsRecordedAndOpensReview(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("fin-held", 80_000, intp(30))
	o := e.order(plan, "payos", "920"+uuid.NewString()[:6], 80_000, 30, time.Now())
	if _, err := e.repo.AdminCancelOrder(context.Background(), o.ID, "op-test", "customer asked"); err != nil {
		t.Fatal(err)
	}
	if r := e.apply(cb(o, "fin-held-1", 0)); !r.Settled || r.Order.CreditGrantStatus != domain.CreditGrantNone {
		t.Fatalf("the money is recorded, nothing is granted: %+v", r)
	}
	if len(e.movements(o.ID)) != 1 || e.reviewKinds(o.ID)["paid_cancelled_order"] != 1 {
		t.Fatal("the movement exists and the held payment is queued for review")
	}
}
