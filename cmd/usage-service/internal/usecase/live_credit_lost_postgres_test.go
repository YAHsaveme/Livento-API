package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-020 against a real PostgreSQL: the liveness write and the lost-Runtime end bound (018 D1).

func (e *lcEnv) livenessAt(s lcSession) *time.Time {
	e.t.Helper()
	var at *time.Time
	err := e.admin.QueryRow(context.Background(), `SELECT last_liveness_at FROM live_credit_session_meters
		WHERE tenant_id = $1 AND business_session_id = $2 AND runtime_session_id = $3 AND generation = $4`,
		s.TenantID, s.BusinessSessionID, s.RuntimeSessionID, s.Generation).Scan(&at)
	if err != nil {
		e.t.Fatal(err)
	}
	return at
}

// terminalRow inserts a C-TERMINAL-001 record the way the API supervisor (or the Runtime) stores it.
func (e *lcEnv) terminalRow(s lcSession, source executioncontract.TerminalSource, class executioncontract.FailureClass, generation string) {
	e.t.Helper()
	id := executioncontract.Identity{TenantID: s.TenantID, BusinessSessionID: s.BusinessSessionID, RuntimeSessionID: s.RuntimeSessionID, Generation: generation}
	rec := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: id, Class: class, DetectedAt: lcT0.Add(500 * time.Second)})
	rec.Source = source
	rec = rec.Seal()
	e.exec(`INSERT INTO ai_runtime_terminal_outcomes (tenant_id, stream_session_id, generation, runtime_session_id, terminal_record_id, record_hash,
			terminal_phase, reason_code, failure_class, business_outcome, source, terminal_sequence, first_ai_broadcast, terminal_at, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'failed', 'execution_failed', $7, 'FAILED', $8, 0, true, $9, $9)`,
		s.TenantID, s.BusinessSessionID, generation, s.RuntimeSessionID, rec.TerminalRecordID, rec.RecordHash, string(class), string(source), rec.TerminalAt)
}

func TestLivenessMovesForwardOnlyAndRefusesAStaleIdentity(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	e.setNow(1000)
	if err := e.leases.RecordLiveness(ctx, s.LiveCreditIdentity, e.at(100)); err != nil {
		t.Fatal(err)
	}
	if got := e.livenessAt(s); got == nil || !got.Equal(e.at(100)) {
		t.Fatalf("first write: %v", got)
	}
	if err := e.leases.RecordLiveness(ctx, s.LiveCreditIdentity, e.at(50)); err != nil {
		t.Fatal(err)
	}
	if got := e.livenessAt(s); !got.Equal(e.at(100)) {
		t.Fatalf("an older observation must never move liveness back: %v", got)
	}
	if err := e.leases.RecordLiveness(ctx, s.LiveCreditIdentity, e.at(1000).Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := e.livenessAt(s); got.After(e.at(1000)) {
		t.Fatalf("a liveness observation is never in the future: %v", got)
	}
	stale := s.LiveCreditIdentity
	stale.Generation = "an-older-generation"
	if err := e.leases.RecordLiveness(ctx, stale, e.at(200)); !errors.Is(err, usecase.ErrLiveCreditStale) {
		t.Fatalf("a generation the API no longer binds must be refused: %v", err)
	}
	foreign := s.LiveCreditIdentity
	foreign.TenantID = "99999999-9999-4999-8999-999999999999"
	if err := e.leases.RecordLiveness(ctx, foreign, e.at(200)); !errors.Is(err, usecase.ErrLiveCreditStale) {
		t.Fatalf("another tenant cannot write liveness for this runtime session: %v", err)
	}
	if err := e.leases.RecordLiveness(ctx, domain.LiveCreditIdentity{TenantID: "not-a-uuid"}, e.at(1)); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
		t.Fatalf("malformed identity: %v", err)
	}
	if rows := e.ledger(s.LiveCreditIdentity); len(rows) != 0 {
		t.Fatalf("liveness must have no ledger effect: %+v", rows)
	}
}

func TestLostRuntimeIsChargedOnlyToItsLastLiveness(t *testing.T) {
	// control: nothing declared lost, so billing runs to the lease limit (60 s lease, live from 10 s)
	control := newLCEnv(t, nil)
	cs := control.seedSession()
	control.grant(cs.TenantID, 1_000_000, "g")
	chainLease(t, control, cs, "a")
	goLive(control, cs)
	control.setNow(40)
	if err := control.leases.RecordLiveness(context.Background(), cs.LiveCreditIdentity, control.at(40)); err != nil {
		t.Fatal(err)
	}
	control.setNow(1000)
	control.pass()
	if got := net(control.ledger(cs.LiveCreditIdentity)); got != ms(50) {
		t.Fatalf("control: liveness alone must change nothing, got %d", got)
	}

	// the same session, declared lost by the API supervisor: only time up to the last liveness is charged
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.setNow(40)
	if err := e.leases.RecordLiveness(context.Background(), s.LiveCreditIdentity, e.at(40)); err != nil {
		t.Fatal(err)
	}
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeLost, s.Generation)
	e.setNow(1000)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(30) {
		t.Fatalf("a lost Runtime is charged from 10 s to the last liveness at 40 s = 30 s, got %d ms", got)
	}
	var finalized bool
	if err := e.admin.QueryRow(context.Background(), `SELECT finalized_at IS NOT NULL FROM live_credit_session_meters WHERE tenant_id = $1`, s.TenantID).Scan(&finalized); err != nil || !finalized {
		t.Fatalf("the meter must be finalized once the end is evidenced: %v %v", finalized, err)
	}
	// a replay of the settlement adds nothing
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(30) {
		t.Fatalf("settlement must be idempotent: %d", got)
	}
	// control_lost is a lost class too
	c := newLCEnv(t, nil)
	cc := c.seedSession()
	c.grant(cc.TenantID, 1_000_000, "g")
	chainLease(t, c, cc, "a")
	goLive(c, cc)
	c.setNow(30)
	_ = c.leases.RecordLiveness(context.Background(), cc.LiveCreditIdentity, c.at(30))
	c.terminalRow(cc, executioncontract.SourceAPISupervisor, executioncontract.FailureControlLost, cc.Generation)
	c.setNow(1000)
	c.pass()
	if got := net(c.ledger(cc.LiveCreditIdentity)); got != ms(20) {
		t.Fatalf("control_lost: %d", got)
	}
}

func TestLostRuntimeWithNoLivenessIsNotChargedAndIsAudited(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeLost, s.Generation)
	e.setNow(1000)
	e.pass()
	rows := e.ledger(s.LiveCreditIdentity)
	if net(rows) != 0 {
		t.Fatalf("no liveness evidence means nothing is proven billable: %+v", rows)
	}
	var audited bool
	for _, r := range rows {
		if r.Kind == "adjustment" && r.Reason == domain.LiveCreditAuditEndBefore && r.AmountMS == 0 {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("the zero charge must carry its audit row: %+v", rows)
	}
}

func TestOnlyASupervisorLostDecisionForThisGenerationBoundsBilling(t *testing.T) {
	for name, tc := range map[string]struct {
		source executioncontract.TerminalSource
		class  executioncontract.FailureClass
		other  bool
	}{
		"runtime-sourced record":       {source: executioncontract.SourceRuntime, class: executioncontract.FailureRuntimeLost},
		"supervisor media failure":     {source: executioncontract.SourceAPISupervisor, class: executioncontract.FailureMediaFailed},
		"supervisor platform failure":  {source: executioncontract.SourceAPISupervisor, class: executioncontract.FailurePlatformFailed},
		"supervisor runtime error":     {source: executioncontract.SourceAPISupervisor, class: executioncontract.FailureRuntimeError},
		"record of another generation": {source: executioncontract.SourceAPISupervisor, class: executioncontract.FailureRuntimeLost, other: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLCEnv(t, nil)
			s := e.seedSession()
			e.grant(s.TenantID, 1_000_000, "g")
			chainLease(t, e, s, "a")
			goLive(e, s)
			e.setNow(40)
			_ = e.leases.RecordLiveness(context.Background(), s.LiveCreditIdentity, e.at(40))
			generation := s.Generation
			if tc.other {
				generation = "an-older-generation"
			}
			e.terminalRow(s, tc.source, tc.class, generation)
			e.setNow(1000)
			e.pass()
			if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(50) {
				t.Fatalf("only a runtime_lost or control_lost supervisor decision for this generation bounds billing; got %d ms", got)
			}
		})
	}
}

func TestSettlementDegradesWhenTheTerminalTableIsNotReadable(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	chainLease(t, e, s, "a")
	goLive(e, s)
	e.setNow(40)
	_ = e.leases.RecordLiveness(context.Background(), s.LiveCreditIdentity, e.at(40))
	e.terminalRow(s, executioncontract.SourceAPISupervisor, executioncontract.FailureRuntimeLost, s.Generation)
	var role string
	if err := e.app.QueryRow(context.Background(), `SELECT current_user`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	e.exec(`REVOKE SELECT ON ai_runtime_terminal_outcomes FROM ` + role)
	t.Cleanup(func() { e.exec(`GRANT SELECT ON ai_runtime_terminal_outcomes TO ` + role) })
	e.setNow(1000)
	e.pass() // must not fail: an unreadable terminal table only means the bound is not applied
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(50) {
		t.Fatalf("without the grant billing falls back to the lease limit, never to an error: %d", got)
	}
	if strings.TrimSpace(role) == "" {
		t.Fatal("role not resolved")
	}
}
