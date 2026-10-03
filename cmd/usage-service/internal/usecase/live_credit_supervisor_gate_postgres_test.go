package usecase_test

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
)

func supEnv(t *testing.T) *lcEnv {
	return newLCEnv(t, func(c *usecase.LiveCreditConfig) { c.SupervisorEnabled = true })
}

func revokeTerminalSelect(e *lcEnv) {
	var role string
	if err := e.app.QueryRow(context.Background(), `SELECT current_user`).Scan(&role); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`REVOKE SELECT ON ai_runtime_terminal_outcomes FROM ` + role)
	e.t.Cleanup(func() { e.exec(`GRANT SELECT ON ai_runtime_terminal_outcomes TO ` + role) })
}

// P1-1: any durable supervisor decision, of ANY failure class, closes the session for leases.
func TestAnySupervisorTerminalDeniesLeaseRenewal(t *testing.T) {
	for _, class := range []executioncontract.FailureClass{executioncontract.FailureRuntimeError, executioncontract.FailureMediaFailed,
		executioncontract.FailurePlatformFailed, executioncontract.FailureRuntimeLost, executioncontract.FailureControlLost} {
		e := supEnv(t)
		s := e.seedSession()
		e.grant(s.TenantID, 1_000_000, "g")
		if d := chainLease(t, e, s, "a"); !d.Granted {
			t.Fatalf("first lease: %+v", d)
		}
		goLive(e, s)
		e.terminalRow(s, executioncontract.SourceAPISupervisor, class, s.Generation)
		e.setNow(30)
		d := chainLease(t, e, s, "renew")
		if d.Granted || d.Reason != usecase.LeaseDeniedClosed {
			t.Fatalf("%s: a supervisor decision must deny renewal (another replica's loop, a recovery scan): %+v", class, d)
		}
		if f := chainLease(t, e, s, "final"); f.Granted {
			t.Fatalf("%s: not even a final lease: %+v", class, f)
		}
	}
	// a runtime-sourced record is the Runtime's own business: the existing rules apply
	e := supEnv(t)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.terminalRow(s, executioncontract.SourceRuntime, executioncontract.FailureRuntimeError, s.Generation)
	e.setNow(30)
	if d := chainLease(t, e, s, "renew"); !d.Granted {
		t.Fatalf("a Runtime-sourced record must not deny by itself: %+v", d)
	}
}

// Replaying an earlier lease request key after a supervisor decision returns the SAME lease: it can never extend.
func TestReplayOfAnEarlierLeaseKeyAfterADecisionCannotExtendTheLease(t *testing.T) {
	e := supEnv(t)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	first := chainLease(t, e, s, "a")
	if !first.Granted {
		t.Fatalf("first: %+v", first)
	}
	goLive(e, s)
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeError, s.Generation)
	e.setNow(30)
	again := chainLease(t, e, s, "a")
	if !again.Granted || !again.Replayed || again.Lease.LeaseID != first.Lease.LeaseID || !again.Lease.GrantedUntil.Equal(first.Lease.GrantedUntil) {
		t.Fatalf("a replay must return the identical lease, never a longer one: %+v vs %+v", again, first)
	}
	if renew := chainLease(t, e, s, "b"); renew.Granted {
		t.Fatalf("a new key is denied: %+v", renew)
	}
}

// P1-2: the meter finalized at lease expiry before the supervisor decided; the late decision must
// reopen it and an append-only adjustment credit must give back the over-charged tail.
func TestLateSupervisorDecisionReopensAFinalizedMeterAndCreditsTheTail(t *testing.T) {
	e := supEnv(t)
	s := e.seedSession()
	ctx := context.Background()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a") // 60 s, live from 10 s
	goLive(e, s)
	e.setNow(40)
	if err := e.leases.RecordLiveness(ctx, s.LiveCreditIdentity, e.at(40)); err != nil {
		t.Fatal(err)
	}
	e.setNow(1000)
	e.pass() // settles and finalizes at the lease limit: 50 s
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(50) {
		t.Fatalf("settled at lease expiry: %d", got)
	}
	if e.count(`SELECT count(*) FROM live_credit_session_meters WHERE tenant_id = $1 AND finalized_at IS NOT NULL AND NOT needs_settle`, s.TenantID) != 1 {
		t.Fatal("the meter must be finalized and clean before the decision")
	}
	// the supervisor now declares the Runtime lost; its last liveness was at 40 s
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeLost, s.Generation)
	if e.count(`SELECT count(*) FROM live_credit_session_meters WHERE tenant_id = $1 AND needs_settle`, s.TenantID) != 1 {
		t.Fatal("recording the supervisor terminal must mark the meter dirty in the same transaction")
	}
	e.pass()
	rows := e.ledger(s.LiveCreditIdentity)
	if got := net(rows); got != ms(30) {
		t.Fatalf("the tail beyond the last liveness must be credited back: net %d, %+v", got, rows)
	}
	var credit bool
	for _, r := range rows {
		if r.Kind == "adjustment" && r.Direction == "credit" && r.AmountMS == ms(20) && r.Reason == "late_evidence_correction" {
			credit = true
		}
	}
	if !credit {
		t.Fatalf("an append-only adjustment credit of 20 s is expected: %+v", rows)
	}
	e.pass()
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(30) || len(e.ledger(s.LiveCreditIdentity)) != len(rows) {
		t.Fatalf("settlement must be idempotent: %d", got)
	}
}

// Disabled = no behavior change: the terminal table is never read, nothing is denied or bounded.
func TestSupervisorAwarenessOffReadsNoTerminalTableAndChangesNothing(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.setNow(40)
	_ = e.leases.RecordLiveness(context.Background(), s.LiveCreditIdentity, e.at(40))
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeLost, s.Generation)
	revokeTerminalSelect(e) // reading it would fail: it must not be read
	if d := chainLease(t, e, s, "renew"); !d.Granted {
		t.Fatalf("a flag-off lease must ignore supervisor records: %+v", d)
	}
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got <= ms(30) {
		t.Fatalf("flag off: no lost bound may apply, got %d", got)
	}
}

// Enabled but the grant is missing: loud failure (never silently charge more).
func TestSupervisorAwarenessOnWithoutTheGrantFailsLoudly(t *testing.T) {
	e := supEnv(t)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	revokeTerminalSelect(e)
	if _, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "k"}); !errors.Is(err, usecase.ErrSupervisorTerminalUnreadable) {
		t.Fatalf("lease: %v", err)
	}
	if _, err := e.settlement.Settle(context.Background(), s.LiveCreditIdentity); !errors.Is(err, usecase.ErrSupervisorTerminalUnreadable) {
		t.Fatalf("settle: %v", err)
	}
	if err := e.repo.CheckSupervisorTerminalReadable(context.Background()); !errors.Is(err, usecase.ErrSupervisorTerminalUnreadable) {
		t.Fatalf("startup check: %v", err)
	}
}
