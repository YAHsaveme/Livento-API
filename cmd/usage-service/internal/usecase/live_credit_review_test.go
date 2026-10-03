package usecase_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

func staleness(c *usecase.LiveCreditConfig) { c.HealthStaleness = 60 * time.Second }

// recordFact accepts one evidence fact directly (as the intake worker would), without settling.
func (e *lcEnv) recordFact(id domain.LiveCreditIdentity, ev domain.LiveCreditEvidence) {
	e.t.Helper()
	status, err := e.repo.RecordIntake(context.Background(), usecase.LiveCreditIntakeRecord{
		WebhookEventID: uuid.NewString(), TenantID: id.TenantID,
		Parsed: &domain.ParsedLiveCreditEvidence{Identity: id, Evidence: ev},
	}, e.at(0))
	if err != nil || status != usecase.IntakeAccepted {
		e.t.Fatalf("record fact: %s %v", status, err)
	}
}

func (e *lcEnv) recordLifecycle(id domain.LiveCreditIdentity, mediaID string, broadcastSec, terminalSec int) {
	e.recordFact(id, domain.LiveCreditEvidence{Kind: "phase_changed", IntervalKind: "phase:warming", IntervalID: "ui:w", Boundary: "start", UsageSequence: 1, OccurredAt: e.at(0)})
	e.recordFact(id, domain.LiveCreditEvidence{Kind: "first_ai_broadcast", IntervalKind: "ai_live", IntervalID: "ui:l", Boundary: "start", UsageSequence: 2, OccurredAt: e.at(broadcastSec), MediaEvidenceID: mediaID})
	e.recordFact(id, domain.LiveCreditEvidence{Kind: "terminal", IntervalKind: "terminal", IntervalID: "ui:t", Boundary: "point", UsageSequence: 3, OccurredAt: e.at(terminalSec), ReasonCode: "normal_end"})
}

func (e *lcEnv) meterState(id domain.LiveCreditIdentity) (finalized, dirty bool) {
	e.t.Helper()
	if err := e.admin.QueryRow(context.Background(), `SELECT finalized_at IS NOT NULL, needs_settle FROM live_credit_session_meters WHERE tenant_id = $1 AND business_session_id = $2 AND generation = $3`,
		id.TenantID, id.BusinessSessionID, id.Generation).Scan(&finalized, &dirty); err != nil {
		e.t.Fatal(err)
	}
	return
}

// ---- finding 1: settlement and lease accounting are serialized per tenant ---------------------

func tenantLockSQL() string { return `SELECT pg_advisory_xact_lock(hashtextextended($1, 19))` }

func TestStandaloneSettlementWaitsForTheTenantLock(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.mediaFor(s, 10, "me-1")
	ctx := context.Background()
	holder, err := e.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, tenantLockSQL(), s.TenantID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.settlement.Settle(ctx, s.LiveCreditIdentity); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("settlement must wait for the per-tenant lock (a lease holds it while it reads balance and accrual), returned %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("settlement never resumed after the lock was released")
	}
}

func TestLeaseWaitsForTheTenantLockToo(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	ctx := context.Background()
	holder, _ := e.admin.Begin(ctx)
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, tenantLockSQL(), s.TenantID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "w"})
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("lease issuance must wait for the per-tenant lock")
	case <-time.After(700 * time.Millisecond):
	}
	_ = holder.Commit(ctx)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("lease never resumed")
	}
}

// Session B settles 145 s while session A asks for a lease: granted + settled never exceeds the
// 150 s balance, whichever side wins the race.
func TestLeaseRacingASettlementNeverOverspends(t *testing.T) {
	const balance, reserve = 150_000, 10_000
	e := newLCEnv(t, func(c *usecase.LiveCreditConfig) { c.ClosingReserveMS = reserve; c.LeaseMS = 60_000 })
	for i := 0; i < 30; i++ {
		a := e.seedSession() // a fresh tenant per iteration
		b := e.seedSecondSession(a)
		e.grant(a.TenantID, balance, "g")
		e.mediaFor(b, 10, "me-1")
		e.recordLifecycle(b.LiveCreditIdentity, "me-1", 10, 155) // 145 s unsettled, B's meter open
		e.setNow(1000)

		var wg sync.WaitGroup
		start := make(chan struct{})
		var granted int64
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if _, err := e.settlement.Settle(context.Background(), b.LiveCreditIdentity); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			d, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: a.LiveCreditIdentity, RequestKey: "race"})
			if err != nil {
				t.Error(err)
				return
			}
			if d.Granted {
				granted = d.Lease.GrantedMS
			}
		}()
		close(start)
		wg.Wait()
		settled := net(e.ledger(b.LiveCreditIdentity))
		if settled+granted > balance {
			t.Fatalf("iteration %d: settled %d + granted %d exceeds the %d balance", i, settled, granted, balance)
		}
	}
}

// ---- finding 2: observation history ---------------------------------------------------------------

func TestObservationHistoryLeavesTheGapUnknown(t *testing.T) {
	e := newLCEnv(t, staleness)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.terminal(3, 310, "normal_end"), "processed", true)
	sample := func(nowSec, okSec int) {
		ok := e.at(okSec)
		e.media.set(id, &domain.LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: e.at(10), MediaOKAt: []time.Time{ok}, PlatformOKAt: []time.Time{ok}})
		e.setNow(nowSec)
		e.pass()
	}
	sample(20, 10)   // 010 reports ok at t=10 ...
	sample(330, 300) // ... and only the latest, t=300, at the next sample: 010 forgot t=10
	// coverage = [10,70] + [300,360]; the session ended at 310: 60 s + 10 s are chargeable
	if got := net(e.ledger(id)); got != ms(70) {
		t.Fatalf("the 70-300 s gap must stay unknown: %d", got)
	}
	if n := e.count(`SELECT count(*) FROM live_credit_health_observations WHERE tenant_id = $1 AND source = 'media'`, s.TenantID); n != 2 {
		t.Fatalf("each distinct observation is kept once: %d", n)
	}
	sample(340, 300) // the same value again: deduplicated
	if n := e.count(`SELECT count(*) FROM live_credit_health_observations WHERE tenant_id = $1`, s.TenantID); n != 4 {
		t.Fatalf("observations are deduplicated on value: %d", n)
	}
	// append-only
	if _, err := e.admin.Exec(context.Background(), `DELETE FROM live_credit_health_observations WHERE tenant_id = $1`, s.TenantID); err == nil {
		t.Fatal("the observation history must be append-only")
	}
}

// ---- finding 3: corroboration pending ------------------------------------------------------------

func TestMeterStaysOpenUntilCorroborationOrTheDeadline(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.terminal(3, 110, "normal_end"), "processed", true)
	e.setNow(300)
	e.pass()
	if fin, _ := e.meterState(id); fin || len(e.ledger(id)) != 0 {
		t.Fatalf("a Runtime-only start must neither charge, audit nor finalize before the deadline: %+v", e.ledger(id))
	}
	// API corroboration arrives before the deadline: it is processed
	e.mediaFor(s, 10, "me-1")
	e.setNow(400)
	e.pass()
	if net(e.ledger(id)) != ms(100) {
		t.Fatalf("late corroboration before the deadline must be charged: %+v", e.ledger(id))
	}
	if fin, _ := e.meterState(id); !fin {
		t.Fatal("a corroborated, ended session finalizes")
	}

	// a second session that is never corroborated: audited at the deadline, then finalized
	o := e.seedSecondSession(s)
	e.emit(o.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(o.LiveCreditIdentity, e.broadcast(2, 10, "me-2"), "processed", true)
	e.emit(o.LiveCreditIdentity, e.terminal(3, 110, "normal_end"), "processed", true)
	e.setNow(500)
	e.pass()
	if fin, _ := e.meterState(o.LiveCreditIdentity); fin || len(e.ledger(o.LiveCreditIdentity)) != 0 {
		t.Fatal("still undecided before the deadline")
	}
	e.setNow(10 + 601)
	e.pass()
	e.pass()
	rows := e.ledger(o.LiveCreditIdentity)
	if len(rows) != 1 || rows[0].Reason != "missing_corroboration" || rows[0].AmountMS != 0 {
		t.Fatalf("one audit row at the deadline: %+v", rows)
	}
	if fin, _ := e.meterState(o.LiveCreditIdentity); !fin {
		t.Fatal("finalized once the deadline has passed")
	}
}

// ---- finding 4: late evidence reopens a finalized meter, and survives a crash ----------------------

type failingMedia struct{}

func (failingMedia) MediaEvidence(context.Context, domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	return nil, errors.New("simulated crash before settlement")
}

func TestLateEvidenceReopensAFinalizedMeterAndSurvivesACrash(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.mediaFor(s, 10, "me-1")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.terminal(3, 110, "normal_end"), "processed", true)
	e.setNow(500)
	e.pass()
	if fin, dirty := e.meterState(id); !fin || dirty || net(e.ledger(id)) != ms(100) {
		t.Fatalf("setup: finalized=%v dirty=%v net=%d", fin, dirty, net(e.ledger(id)))
	}

	// delayed unusable evidence is accepted, then the worker "crashes" before settling it
	e.emit(id, e.unusableStart(4, 20, 30, "runtime"), "processed", true)
	e.emit(id, e.unusableEnd(5, 20, 50, "runtime"), "processed", true)
	crashing := usecase.NewLiveCreditSettlement(e.repo, failingMedia{}, e.cfg, func() time.Time { return e.at(500) })
	crashed := usecase.NewLiveCreditIntake(e.repo, crashing, e.cfg, func() time.Time { return e.at(500) }, nil)
	if _, err := crashed.RunOnce(context.Background()); err == nil {
		t.Fatal("the simulated crash must surface")
	}
	if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 AND status = 'accepted'`, s.TenantID) != 5 {
		t.Fatal("the late evidence was durably accepted")
	}
	if fin, dirty := e.meterState(id); !fin || !dirty {
		t.Fatalf("accepting late evidence must mark the finalized meter dirty in the same transaction: finalized=%v dirty=%v", fin, dirty)
	}
	if net(e.ledger(id)) != ms(100) {
		t.Fatal("nothing settled yet")
	}

	// restart: the intake anti-join no longer returns those rows, but the dirty meter is swept
	e.build()
	e.pass()
	if got := net(e.ledger(id)); got != ms(80) {
		t.Fatalf("the correction must be applied on the next sweep: %d", got)
	}
	if _, dirty := e.meterState(id); dirty {
		t.Fatal("settlement clears the dirty flag")
	}
}

// ---- finding 5: closure follows the evidence, not accounting finalization --------------------------

func TestLeaseIsDeniedOnceTheEndingIsEvidencedEvenWhileUnfinalized(t *testing.T) {
	e := newLCEnv(t, staleness)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	ctx := context.Background()
	e.grant(s.TenantID, 1_000_000, "g")
	if d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: id, RequestKey: "l1"}); err != nil || !d.Granted {
		t.Fatalf("first lease: %+v %v", d, err)
	}
	e.mediaFor(s, 10, "me-1") // never observed healthy: UNKNOWN time keeps the meter unfinalized
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.phase("ending", 3, 50), "processed", true)
	e.setNow(30)
	e.pass()
	e.setNow(55)
	d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: id, RequestKey: "l2"})
	if err != nil || d.Granted || d.Reason != usecase.LeaseDeniedClosed {
		t.Fatalf("an evidenced ending denies the renewal: %+v %v", d, err)
	}
	if fin, _ := e.meterState(id); fin {
		t.Fatal("the premise: the meter is not finalized (unknown health time awaits reconciliation)")
	}
}
