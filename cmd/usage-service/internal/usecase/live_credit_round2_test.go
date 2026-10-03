package usecase_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/repository"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// ---- 1: a poison row must not wedge intake -------------------------------------------------------

func TestPoisonRowsNeverBlockOtherTenantsIntake(t *testing.T) {
	e := newLCEnv(t, nil)
	poison, innocent := e.seedSession(), e.seedSession()

	// signature-valid rows whose fields exceed the intake columns (reason_code VARCHAR(64),
	// health_source VARCHAR(16)); they sort first by received_at
	id, body := e.envelope(poison.LiveCreditIdentity, e.phase("warming", 1, 0))
	e.emitBody(poison.TenantID, id, strings.Replace(body2s(body), `"reason_code":""`, `"reason_code":"`+strings.Repeat("r", 100)+`"`, 1), "processed", true)
	id2, body2 := e.envelope(poison.LiveCreditIdentity, e.phase("selling", 2, 5))
	e.emitBody(poison.TenantID, id2, strings.Replace(body2s(body2), `"health_source":"runtime"`, `"health_source":"`+strings.Repeat("h", 40)+`"`, 1), "processed", true)
	e.emit(innocent.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)

	stats := e.pass()
	if stats.ByStatus[usecase.IntakeInvalid] != 2 || stats.ByStatus[usecase.IntakeAccepted] != 1 || stats.Failed != 0 {
		t.Fatalf("the parser must reject over-long fields and the innocent row must be accepted: %+v", stats)
	}
	for _, reason := range []string{"reason_code_too_long", "health_source_invalid"} {
		if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 AND status_reason = $2`, poison.TenantID, reason) != 1 {
			t.Fatalf("missing invalid reason %s", reason)
		}
	}
	if again := e.pass(); again.Read != 0 {
		t.Fatalf("decided rows never come back: %+v", again)
	}
}

func body2s(b []byte) string { return string(b) }

// Even a row the parser lets through but the database refuses is recorded invalid (not retried
// first on every pass).
func TestDatabaseRefusedRowIsRecordedInvalidNotRetriedForever(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	status, err := e.repo.RecordIntake(context.Background(), usecase.LiveCreditIntakeRecord{
		WebhookEventID: "7b0b6c52-0000-4000-8000-000000000001", TenantID: s.TenantID,
		Parsed: &domain.ParsedLiveCreditEvidence{Identity: s.LiveCreditIdentity, Evidence: domain.LiveCreditEvidence{
			Kind: "phase_changed", IntervalKind: "phase:warming", IntervalID: "ui:x", Boundary: "start", UsageSequence: 1, OccurredAt: e.at(0),
			ReasonCode: strings.Repeat("r", 100)}},
	}, e.at(0))
	if err != nil || status != usecase.IntakeInvalid {
		t.Fatalf("a database-refused row must become invalid, got %q %v", status, err)
	}
	if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 AND status = 'invalid' AND status_reason LIKE 'rejected_by_database_%'`, s.TenantID) != 1 {
		t.Fatal("the rejection must be audited with its SQLSTATE")
	}
}

type flakyStore struct {
	*repository.PostgresLiveCreditRepository
	failFor string
}

func (f flakyStore) RecordIntake(ctx context.Context, rec usecase.LiveCreditIntakeRecord, now time.Time) (string, error) {
	if rec.WebhookEventID == f.failFor {
		return "", errors.New("simulated transient failure")
	}
	return f.PostgresLiveCreditRepository.RecordIntake(ctx, rec, now)
}

func TestOneRowFailureDoesNotAbortTheBatch(t *testing.T) {
	e := newLCEnv(t, nil)
	bad, good := e.seedSession(), e.seedSession()
	e.emit(bad.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(good.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	rows, err := e.repo.PendingEvidence(context.Background(), 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %d", err, len(rows))
	}
	store := flakyStore{PostgresLiveCreditRepository: e.repo, failFor: rows[0].WebhookEventID}
	clock := func() time.Time { return e.at(0) }
	intake := usecase.NewLiveCreditIntake(store, usecase.NewLiveCreditSettlement(store, e.media, e.cfg, clock), e.cfg, clock, nil)
	stats, err := intake.RunOnce(context.Background())
	if err != nil || stats.Failed != 1 || stats.ByStatus[usecase.IntakeAccepted] != 1 {
		t.Fatalf("the failing row is counted and the batch continues: %+v %v", stats, err)
	}
}

// ---- 2: no second pool connection while a transaction holds the tenant lock --------------------------

func TestLeaseWorksOnAOneConnectionPoolWithTwoOpenSessions(t *testing.T) {
	e := newLCEnv(t, nil)
	a := e.seedSession()
	b := e.seedSecondSession(a)
	e.grant(a.TenantID, 1_000_000, "g")
	e.recordFact(b.LiveCreditIdentity, domain.LiveCreditEvidence{Kind: "phase_changed", IntervalKind: "phase:warming", IntervalID: "ui:w", Boundary: "start", UsageSequence: 1, OccurredAt: e.at(0)})

	one := lcPool(t, "LIVENTO_018_TEST_APP_DATABASE_URL", 1)
	repo := repository.NewPostgresLiveCreditRepository(one)
	clock := func() time.Time { return e.at(0) }
	settlement := usecase.NewLiveCreditSettlement(repo, repo, e.cfg, clock) // the REAL media source
	leases := usecase.NewLiveCreditLeases(repo, settlement, repo, e.cfg, clock)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	d, err := leases.IssueLease(ctx, usecase.LeaseRequest{Identity: a.LiveCreditIdentity, RequestKey: "one-conn"})
	if err != nil || !d.Granted {
		t.Fatalf("a lease must not need a second connection while holding the tenant lock: %+v %v", d, err)
	}
}

// ---- 3: the clock is read inside the transaction, and never goes backwards -------------------------

func TestSettlementClockIsReadAfterTheTenantLock(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.mediaFor(s, 10, "me-1")
	var nowSec atomic.Int64
	nowSec.Store(40)
	clock := func() time.Time { return e.at(int(nowSec.Load())) }
	settlement := usecase.NewLiveCreditSettlement(e.repo, e.media, e.cfg, clock)
	ctx := context.Background()
	holder, _ := e.admin.Begin(ctx)
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, tenantLockSQL(), s.TenantID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := settlement.Settle(ctx, s.LiveCreditIdentity); done <- err }()
	time.Sleep(500 * time.Millisecond)
	nowSec.Store(100) // time passes while the settler waits for the lock
	_ = holder.Commit(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var settledAt time.Time
	if err := e.admin.QueryRow(ctx, `SELECT settled_at FROM live_credit_session_meters WHERE tenant_id = $1`, s.TenantID).Scan(&settledAt); err != nil || !settledAt.Equal(e.at(100)) {
		t.Fatalf("the settler must use the time after it got the lock: %v %v", settledAt, err)
	}
}

func TestADelayedSettlerNeverSettlesThroughAnEarlierTime(t *testing.T) {
	e := newLCEnv(t, nil)
	ctx := context.Background()
	settlerAt := func(sec int) *usecase.LiveCreditSettlement {
		return usecase.NewLiveCreditSettlement(e.repo, e.media, e.cfg, func() time.Time { return e.at(sec) })
	}

	// an open session: the second settler started with a clock at t=40 after the first committed t=100
	open := e.seedSession()
	e.mediaFor(open, 10, "me-1")
	e.recordFact(open.LiveCreditIdentity, domain.LiveCreditEvidence{Kind: "phase_changed", IntervalKind: "phase:warming", IntervalID: "ui:w", Boundary: "start", UsageSequence: 1, OccurredAt: e.at(0)})
	e.recordFact(open.LiveCreditIdentity, domain.LiveCreditEvidence{Kind: "first_ai_broadcast", IntervalKind: "ai_live", IntervalID: "ui:l", Boundary: "start", UsageSequence: 2, OccurredAt: e.at(10), MediaEvidenceID: "me-1"})
	if _, err := settlerAt(100).Settle(ctx, open.LiveCreditIdentity); err != nil {
		t.Fatal(err)
	}
	before := len(e.ledger(open.LiveCreditIdentity))
	if _, err := settlerAt(40).Settle(ctx, open.LiveCreditIdentity); err != nil {
		t.Fatal(err)
	}
	rows := e.ledger(open.LiveCreditIdentity)
	if len(rows) != before || net(rows) != ms(90) {
		t.Fatalf("no spurious correction credit: %+v", rows)
	}
	var through time.Time
	_ = e.admin.QueryRow(ctx, `SELECT settled_through FROM live_credit_session_meters WHERE tenant_id = $1 AND business_session_id = $2`, open.TenantID, open.BusinessSessionID).Scan(&through)
	if !through.Equal(e.at(100)) {
		t.Fatalf("settled_through must not move backwards: %v", through)
	}

	// a finalized session must stay finalized
	done := e.seedSecondSession(open)
	e.mediaFor(done, 10, "me-1")
	e.recordLifecycle(done.LiveCreditIdentity, "me-1", 10, 110)
	if _, err := settlerAt(500).Settle(ctx, done.LiveCreditIdentity); err != nil {
		t.Fatal(err)
	}
	if fin, _ := e.meterState(done.LiveCreditIdentity); !fin {
		t.Fatal("setup: finalized")
	}
	if _, err := settlerAt(40).Settle(ctx, done.LiveCreditIdentity); err != nil {
		t.Fatal(err)
	}
	if fin, _ := e.meterState(done.LiveCreditIdentity); !fin || net(e.ledger(done.LiveCreditIdentity)) != ms(100) {
		t.Fatal("a late settler with an old clock must not reopen or change a finalized meter")
	}
}

// ---- 4: an unresolved H4 gap is decided, not open forever ---------------------------------------------

func TestUnresolvedGapIsDecidedAndStopsHoldingEntitlement(t *testing.T) {
	e := newLCEnv(t, nil)
	a := e.seedSession()
	b := e.seedSecondSession(a)
	e.grant(a.TenantID, 1_000_000, "g")
	e.mediaFor(a, 10, "me-1")
	e.emit(a.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(a.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(a.LiveCreditIdentity, e.terminal(4, 400, "normal_end"), "processed", true) // sequence 3 is missing
	e.setNow(2000)
	e.pass()
	e.pass()
	rows := e.ledger(a.LiveCreditIdentity)
	if len(rows) != 1 || rows[0].Reason != "unbilled_missing_evidence" || rows[0].AmountMS != 0 {
		t.Fatalf("the H4 audit and nothing else: %+v", rows)
	}
	if fin, _ := e.meterState(a.LiveCreditIdentity); !fin {
		t.Fatal("past the reconciliation wait the gap is decided: the meter finalizes")
	}
	d, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: b.LiveCreditIdentity, RequestKey: "after-gap"})
	if err != nil || !d.Granted || d.AvailableMS != 1_000_000 {
		t.Fatalf("time that was never charged must not keep reducing the tenant's entitlement: %+v %v", d, err)
	}

	// a gap filled LATER still settles through the dirty path
	e.emit(a.LiveCreditIdentity, e.phase("selling", 3, 20), "processed", true)
	e.pass()
	if got := net(e.ledger(a.LiveCreditIdentity)); got != ms(390) {
		t.Fatalf("a late fill must settle the rest: %d", got)
	}
	if fin, dirty := e.meterState(a.LiveCreditIdentity); !fin || dirty {
		t.Fatalf("finalized=%v dirty=%v", fin, dirty)
	}
}

// ---- 5: the settlement key survives correction cycles -----------------------------------------------

func TestSettlementKeyDoesNotCollideAfterCorrectionCycles(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.recordLifecycle(id, "me-1", 10, 110)
	start, end := e.at(20), e.at(60)
	withInterval := &domain.LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: e.at(10), Unusable: []domain.LiveCreditInterval{{Start: start, End: &end}}}
	without := &domain.LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: e.at(10)}
	e.setNow(500)
	for i, step := range []struct {
		m    *domain.LiveCreditMedia
		want int64
	}{{without, 100}, {withInterval, 60}, {without, 100}, {withInterval, 60}, {without, 100}, {withInterval, 60}} {
		e.media.set(id, step.m)
		if _, err := e.settlement.Settle(context.Background(), id); err != nil {
			t.Fatalf("cycle %d: %v", i, err)
		}
		if got := net(e.ledger(id)); got != ms(int(step.want)) {
			t.Fatalf("cycle %d: net %d want %d", i, got, ms(int(step.want)))
		}
	}
}

// ---- 6: TRUNCATE is blocked on the append-only tables ------------------------------------------------

func TestAppendOnlyTablesRejectTruncate(t *testing.T) {
	e := newLCEnv(t, nil)
	for _, table := range []string{"live_credit_ledger_entries", "live_credit_evidence_intake", "live_credit_health_observations"} {
		if _, err := e.admin.Exec(context.Background(), `TRUNCATE `+table); err == nil {
			t.Fatalf("TRUNCATE %s must be rejected by the append-only trigger", table)
		}
	}
}
