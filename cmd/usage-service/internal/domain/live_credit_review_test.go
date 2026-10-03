package domain

import (
	"testing"
	"time"
)

// A meter finalizes only when the start is decided: corroborated, mismatched, or the
// reconciliation wait has elapsed (and the H5 audit is written at that deadline).
func TestBillableFinalizationWaitsForTheCorroborationDeadline(t *testing.T) {
	tl := live().terminal(110, "normal_end") // Runtime broadcast at 10, terminal at 110, no API media
	at300 := Billable(BillableInput{Evidence: tl.ev, Now: at(300), Policy: gateOn})
	if at300.Finalized || len(at300.Audits) != 0 || at300.LowerMS != 0 {
		t.Fatalf("before the deadline the meter must stay open with no audit: %+v", at300)
	}
	// the API corroboration arrives before the deadline: it is processed and the meter finalizes
	corroborated := Billable(BillableInput{Evidence: tl.ev, Media: media(10, "me-1"), Now: at(400), Policy: gateOn})
	if corroborated.LowerMS != ms(100) || !corroborated.Finalized {
		t.Fatalf("late corroboration before the deadline must be charged: %+v", corroborated)
	}
	// at the deadline the audit is written and the meter finalizes
	deadline := Billable(BillableInput{Evidence: tl.ev, Now: at(10 + 600), Policy: gateOn})
	if !deadline.Finalized || len(deadline.Audits) != 1 || deadline.Audits[0] != LiveCreditAuditUncorrobo || deadline.LowerMS != 0 {
		t.Fatalf("at the deadline: %+v", deadline)
	}
	// the API side alone (no Runtime row) follows the same rule
	apiOnly := (&lcTimeline{}).phase("warming", 0).terminal(110, "normal_end")
	if r := Billable(BillableInput{Evidence: apiOnly.ev, Media: media(10, "me-1"), Now: at(300), Policy: gateOn}); r.Finalized {
		t.Fatalf("API-only start must stay open before the deadline: %+v", r)
	}
	if r := Billable(BillableInput{Evidence: apiOnly.ev, Media: media(10, "me-1"), Now: at(10 + 600), Policy: gateOn}); !r.Finalized || len(r.Audits) != 1 {
		t.Fatalf("API-only start at the deadline: %+v", r)
	}
	// neither side exists (never live, cancelled): nothing to wait for
	never := (&lcTimeline{}).phase("warming", 0).phase("ending", 50)
	if r := Billable(BillableInput{Evidence: never.ev, Now: at(60), Policy: gateOn}); !r.Finalized {
		t.Fatalf("a session that never went live finalizes at its end: %+v", r)
	}
	// billing start gated off: no corroboration is awaited
	if r := Billable(BillableInput{Evidence: tl.ev, Now: at(300), Policy: LiveCreditPolicy{ReconciliationWait: 10 * time.Minute}}); !r.Finalized {
		t.Fatalf("gated off: %+v", r)
	}
}

// Closed follows the evidenced ending/terminal boundary, whatever the accounting state.
func TestBillableClosedFollowsTheEvidencedBoundary(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10)} // never observed: unknown time pending
	ended := Billable(BillableInput{Evidence: live().phase("ending", 50).ev, Media: m, Now: at(55), Policy: policy})
	if ended.Finalized || !ended.Closed {
		t.Fatalf("an ended session awaiting reconciliation is closed but not finalized: %+v", ended)
	}
	if open := Billable(BillableInput{Evidence: live().ev, Media: m, Now: at(55), Policy: policy}); open.Closed {
		t.Fatalf("an open session is not closed: %+v", open)
	}
	if future := Billable(BillableInput{Evidence: live().phase("ending", 50).ev, Media: m, Now: at(40), Policy: policy}); future.Closed {
		t.Fatalf("an ending that has not happened yet (by the clock) is not closed: %+v", future)
	}
	terminal := Billable(BillableInput{Evidence: live().terminal(50, "execution_failed").ev, Media: m, Now: at(55), Policy: policy})
	if !terminal.Closed {
		t.Fatalf("a terminal closes: %+v", terminal)
	}
	// even beyond a sequence gap the boundary counts as evidenced
	gap := live()
	gap.seq++
	gap.phase("ending", 50)
	if r := Billable(BillableInput{Evidence: gap.ev, Media: m, Now: at(55), Policy: policy}); !r.Closed {
		t.Fatalf("an ending beyond a gap is still evidence: %+v", r)
	}
}

// An unresolved sequence gap past the reconciliation wait is decided (H4): audited and finalized,
// so it stops holding entitlement; before the wait it stays open.
func TestBillableUnresolvedGapIsDecidedAfterTheWait(t *testing.T) {
	l := live()
	l.seq++ // sequence 3 is missing
	l.terminal(400, "normal_end")
	m := media(10, "me-1")
	before := Billable(BillableInput{Evidence: l.ev, Media: m, Now: at(400 + 599), Policy: gateOn})
	if before.GapDecided || before.Finalized || len(before.Audits) != 0 {
		t.Fatalf("before the wait the gap is still open: %+v", before)
	}
	after := Billable(BillableInput{Evidence: l.ev, Media: m, Now: at(400 + 600), Policy: gateOn})
	if !after.GapDecided || !after.Finalized || after.LowerMS != 0 || len(after.Audits) != 1 || after.Audits[0] != LiveCreditAuditMissingEvid {
		t.Fatalf("after the wait the gap is decided: %+v", after)
	}
	// filling it later still settles everything
	l.ev = append(l.ev, LiveCreditEvidence{Kind: LiveCreditKindPhaseChanged, IntervalKind: "phase:selling", IntervalID: "ui:s", Boundary: "start", UsageSequence: 3, OccurredAt: at(20)})
	filled := Billable(BillableInput{Evidence: l.ev, Media: m, Now: at(5000), Policy: gateOn})
	if filled.GapDecided || filled.LowerMS != ms(390) || !filled.Finalized {
		t.Fatalf("a late fill settles the rest: %+v", filled)
	}
}
