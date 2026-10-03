package usecase_test

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// The billing cutoff is the end of the CONTIGUOUS lease chain. A replacement lease issued after a
// lapse (no start evidence yet) must not extend billing over the lapsed gap when the evidence
// arrives late: the Runtime stopped the session at the first lease's expiry.

func chainLease(t *testing.T, e *lcEnv, s lcSession, key string) usecase.LeaseDecision {
	t.Helper()
	d, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func billedMS(e *lcEnv, s lcSession) int64 {
	var billed int64
	_ = e.admin.QueryRow(context.Background(), `SELECT billed_ms_total FROM live_credit_session_meters WHERE tenant_id = $1`, s.TenantID).Scan(&billed)
	return billed
}

func goLive(e *lcEnv, s lcSession) {
	e.mediaFor(s, 10, "me-1")
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
}

func TestLeaseLapsedGapIsNotBilledWhenEvidenceArrivesAfterTheReplacementLease(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a") // 60 s, live from t=10 in reality; the Runtime stops at 60
	e.setNow(61)
	if d := chainLease(t, e, s, "b"); !d.Granted { // no start evidence yet: a fresh lease is issued
		t.Fatalf("replacement lease: %+v", d)
	}
	goLive(e, s) // the evidence lags
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(50) {
		t.Fatalf("billing must stop at the first lease's expiry (60-10 s), got %d ms", got)
	}
	if billed := billedMS(e, s); billed != ms(50) {
		t.Fatalf("meter: %d", billed)
	}
}

func TestLeaseLapsedGapWithTerminalEvidenceStopsAtTheEvidencedEnd(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	e.setNow(61)
	chainLease(t, e, s, "b")
	goLive(e, s)
	e.emit(s.LiveCreditIdentity, e.phase("ending", 3, 30), "processed", true)
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(20) {
		t.Fatalf("an evidenced end inside the first lease wins: %d", got)
	}
}

func TestLeaseEvidenceBeforeTheReplacementLeaseStillDeniesIt(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.pass()
	e.setNow(61)
	if d := chainLease(t, e, s, "b"); d.Granted || d.Reason != usecase.LeaseDeniedExpired {
		t.Fatalf("a started session's lapsed lease is final: %+v", d)
	}
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(50) {
		t.Fatalf("charged through the first lease only: %d", got)
	}
}

func TestLeaseGapFreeChainBillsThroughTheLastLease(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	e.setNow(30)
	if d := chainLease(t, e, s, "b"); !d.Granted { // renewed before expiry: until = 90
		t.Fatalf("%+v", d)
	}
	goLive(e, s)
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(80) {
		t.Fatalf("an unbroken chain bills to the last lease (90-10 s): %d", got)
	}
}
