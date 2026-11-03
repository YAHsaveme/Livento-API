package usecase_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

func ms(sec int) int64 { return int64(sec) * 1000 }

// ---- S2: intake -----------------------------------------------------------------------------

func TestIntakeReadsSignedRowsInAnyStatusAndNothingElse(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processing", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "failed", true) // the claim is durable whatever processing did
	e.emit(s.LiveCreditIdentity, e.phase("selling", 3, 20), "processed", true)
	e.emit(s.LiveCreditIdentity, e.phase("closing", 4, 30), "processed", false) // unsigned: never ingested
	e.emitRow(s.LiveCreditIdentity, e.phase("ending", 5, 40), "processed", true, "ai.usage.reported", "ai_runtime", time.Time{})
	e.emitRow(s.LiveCreditIdentity, e.phase("ending", 5, 40), "processed", true, "ai.execution.usage_evidence", "other_source", time.Time{})

	stats := e.pass()
	if stats.Read != 3 || stats.ByStatus[usecase.IntakeAccepted] != 3 {
		t.Fatalf("exactly the three signed evidence rows are ingested: %+v", stats)
	}
	if n := e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1`, s.TenantID); n != 3 {
		t.Fatalf("intake rows = %d", n)
	}
}

func TestIntakeValidationAndBinding(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity

	// forged event id: body and row agree, the length-prefixed hash does not.
	realID, body := e.envelope(id, e.phase("warming", 1, 0))
	forged := "ue:" + strings.Repeat("0", 64)
	e.emitBody(id.TenantID, forged, strings.ReplaceAll(string(body), realID, forged), "processed", true)

	// wrong tenant: the body claims another tenant than the row's.
	tenantID, tenantBody := e.envelope(id, e.phase("selling", 2, 20))
	e.emitBody(id.TenantID, tenantID, strings.Replace(string(tenantBody), `"tenant_id":"`+id.TenantID+`","timestamp"`, `"tenant_id":"`+uuid.NewString()+`","timestamp"`, 1), "processed", true)

	// stale generation: the API now binds a different generation than the evidence carries.
	stale := id
	stale.Generation = "old-generation"
	e.emit(stale, e.phase("warming", 1, 0), "processed", true)

	// a good row
	e.emit(id, e.phase("warming", 1, 0), "processed", true)

	stats := e.pass()
	if stats.ByStatus[usecase.IntakeInvalid] != 2 || stats.ByStatus[usecase.IntakeStale] != 1 || stats.ByStatus[usecase.IntakeAccepted] != 1 {
		t.Fatalf("statuses: %+v", stats.ByStatus)
	}
	for _, reason := range []string{"event_id_forged", "tenant_mismatch", "stale_generation"} {
		if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 AND status_reason = $2`, id.TenantID, reason) != 1 {
			t.Fatalf("missing audited reason %s", reason)
		}
	}
	if got := e.ledger(id); len(got) != 0 {
		t.Fatalf("invalid and stale rows are never billed: %+v", got)
	}
}

func TestIntakeEvidenceForAnotherTenantsRuntimeSessionIsInvalid(t *testing.T) {
	e := newLCEnv(t, nil)
	victim := e.seedSession()
	attacker := e.seedSession()
	// the attacker tenant reports evidence naming the victim's runtime session
	forged := attacker.LiveCreditIdentity
	forged.RuntimeSessionID, forged.BusinessSessionID, forged.Generation = victim.RuntimeSessionID, victim.BusinessSessionID, victim.Generation
	e.emit(forged, e.phase("warming", 1, 0), "processed", true)
	stats := e.pass()
	if stats.ByStatus[usecase.IntakeInvalid] != 1 || e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE status = 'accepted'`) != 0 {
		t.Fatalf("cross-tenant evidence must be invalid: %+v", stats.ByStatus)
	}
	if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1`, victim.TenantID) != 0 {
		t.Fatal("nothing may be written under the victim tenant")
	}
}

func TestIntakeWaitsForTheGenerationThenGivesUp(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	unbound := s.LiveCreditIdentity
	unbound.RuntimeSessionID = "rt-not-yet-bound"
	e.emitRow(unbound, e.phase("warming", 1, 0), "processed", true, "ai.execution.usage_evidence", "ai_runtime", e.at(0))
	e.setNow(60)
	if stats := e.pass(); stats.Skipped != 1 || e.count(`SELECT count(*) FROM live_credit_evidence_intake`) != 0 {
		t.Fatalf("a row for a runtime session the API has not bound yet is retried, not decided: %+v", stats)
	}
	e.makeRetriesDue()
	e.setNow(700) // past the 10 minute reconciliation wait
	if stats := e.pass(); stats.ByStatus[usecase.IntakeStale] != 1 {
		t.Fatalf("after the wait it is stale: %+v", stats)
	}
}

// API-5: a row that cannot be decided yet is deferred, so it can no longer fill every batch and hold
// later, decidable rows back; it comes back once its retry time has passed, with a growing backoff.
func TestDeferredRowDoesNotBlockLaterRowsAndComesBackWhenDue(t *testing.T) {
	e := newLCEnv(t, func(c *usecase.LiveCreditConfig) { c.IntakeBatch = 1 })
	s := e.seedSession()
	unbound := s.LiveCreditIdentity
	unbound.RuntimeSessionID = "rt-not-yet-bound"
	// oldest row first: received long before the bindable row below
	waiting := e.emitRow(unbound, e.phase("warming", 1, 0), "processed", true, "ai.execution.usage_evidence", "ai_runtime", e.at(0))
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)

	if stats := e.pass(); stats.Read != 1 || stats.Skipped != 1 {
		t.Fatalf("the oldest row cannot be decided yet and is skipped: %+v", stats)
	}
	retry := `SELECT count(*) FROM live_credit_evidence_retry r JOIN webhook_events w ON w.id = r.webhook_event_id
		WHERE w.event_id = $1 AND r.attempts = $2 AND r.next_attempt_at > now()`
	if e.count(retry, waiting, 1) != 1 {
		t.Fatal("the skipped row must be scheduled for a later attempt")
	}
	if e.count(`SELECT count(*) FROM live_credit_pending_evidence_v1(10) WHERE event_id = $1`, waiting) != 0 {
		t.Fatal("a deferred row is not returned again before its retry time")
	}
	// batch size 1: before the fix the waiting row came back first on every pass
	if stats := e.pass(); stats.Read != 1 || stats.Skipped != 0 || stats.ByStatus[usecase.IntakeAccepted] != 1 {
		t.Fatalf("the later, bindable row is processed on the next pass: %+v", stats)
	}
	if again := e.pass(); again.Read != 0 {
		t.Fatalf("nothing is due: %+v", again)
	}

	e.makeRetriesDue()
	if stats := e.pass(); stats.Read != 1 || stats.Skipped != 1 {
		t.Fatalf("once due the row is read again and, still unbound inside the wait, skipped again: %+v", stats)
	}
	if e.count(retry, waiting, 2) != 1 {
		t.Fatal("the second deferral counts the attempt and schedules a later retry")
	}
	if e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE status_reason = 'unbound_runtime_session'`) != 0 {
		t.Fatal("deferral never decides a row")
	}
	e.makeRetriesDue()
	e.setNow(700) // past the 10 minute reconciliation wait: decided exactly as without a deferral
	if stats := e.pass(); stats.ByStatus[usecase.IntakeStale] != 1 {
		t.Fatalf("after the wait it is stale: %+v", stats)
	}

	// The next deferral cleans retry records that no longer delay anything: the decided row's goes.
	other := s.LiveCreditIdentity
	other.RuntimeSessionID = "rt-also-not-bound"
	later := e.emitRow(other, e.phase("warming", 1, 650), "processed", true, "ai.execution.usage_evidence", "ai_runtime", e.at(650))
	if stats := e.pass(); stats.Read != 1 || stats.Skipped != 1 {
		t.Fatalf("the new unbound row is skipped and deferred: %+v", stats)
	}
	if e.count(`SELECT count(*) FROM live_credit_evidence_retry r JOIN webhook_events w ON w.id = r.webhook_event_id WHERE w.event_id = $1`, waiting) != 0 {
		t.Fatal("the retry record of a decided row must be removed")
	}
	if e.count(retry, later, 1) != 1 {
		t.Fatal("the new row is deferred as usual")
	}
	// A record not deferred for a day is removed too (the row itself stays pending, nothing is lost).
	e.exec(`UPDATE live_credit_evidence_retry SET updated_at = now() - interval '2 days', next_attempt_at = now() - interval '1 second'`)
	if e.count(`SELECT count(*) FROM live_credit_pending_evidence_v1(10) WHERE event_id = $1`, later) != 1 {
		t.Fatal("an overdue row is pending again")
	}
	third := s.LiveCreditIdentity
	third.RuntimeSessionID = "rt-third-not-bound"
	e.emitRow(third, e.phase("warming", 1, 660), "processed", true, "ai.execution.usage_evidence", "ai_runtime", e.at(660))
	e.pass() // batch size 1: defers the oldest pending row, which is `later` again
	if e.count(retry, later, 1) != 1 {
		t.Fatal("the stale record was removed before the new deferral, so attempts restart at 1")
	}
}

func TestIntakeSemanticDeduplication(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	record := func(kind string, seq int64, sec int, mediaID string) string {
		interval := domain.LiveCreditIntervalID(s.LiveCreditIdentity, "ai_live", "")
		status, err := e.repo.RecordIntake(ctx, usecase.LiveCreditIntakeRecord{
			WebhookEventID: uuid.NewString(), TenantID: s.TenantID,
			Parsed: &domain.ParsedLiveCreditEvidence{Identity: s.LiveCreditIdentity, Evidence: domain.LiveCreditEvidence{
				Kind: kind, IntervalKind: "ai_live", IntervalID: interval, Boundary: "start", UsageSequence: seq, OccurredAt: e.at(sec), MediaEvidenceID: mediaID}},
		}, e.at(0))
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	if got := record("first_ai_broadcast", 2, 10, "me-1"); got != usecase.IntakeAccepted {
		t.Fatalf("first: %s", got)
	}
	// two event ids (two webhook rows) for one (identity, interval_id, boundary) are one fact
	if got := record("first_ai_broadcast", 2, 10, "me-1"); got != usecase.IntakeDuplicate {
		t.Fatalf("same fact again must be a duplicate: %s", got)
	}
	// a different second start for the same interval id is a conflict, audited and never billed
	if got := record("first_ai_broadcast", 2, 99, "me-1"); got != usecase.IntakeConflict {
		t.Fatalf("a different start must conflict: %s", got)
	}
	if got := record("first_ai_broadcast", 7, 10, "me-OTHER"); got != usecase.IntakeConflict {
		t.Fatalf("a different media evidence id must conflict: %s", got)
	}
	st := e.intakeStatus(s.LiveCreditIdentity)
	if st[usecase.IntakeAccepted] != 1 || st[usecase.IntakeDuplicate] != 1 || st[usecase.IntakeConflict] != 2 {
		t.Fatalf("statuses: %+v", st)
	}
	// the database enforces it too, whatever the application does
	_, err := e.admin.Exec(ctx, `INSERT INTO live_credit_evidence_intake (tenant_id, webhook_event_id, status, business_session_id, runtime_session_id, generation, kind, interval_kind, interval_id, boundary, usage_sequence, occurred_at)
		SELECT tenant_id, gen_random_uuid(), 'accepted', business_session_id, runtime_session_id, generation, kind, interval_kind, interval_id, boundary, 55, occurred_at
		  FROM live_credit_evidence_intake WHERE status = 'accepted' LIMIT 1`)
	if err == nil {
		t.Fatal("the partial unique index must reject a second accepted fact")
	}
	if got := e.ledger(s.LiveCreditIdentity); len(got) != 0 {
		t.Fatalf("conflicts are never billed: %+v", got)
	}
}

// ---- S3: settlement -------------------------------------------------------------------------

func TestSettlementFullLifecycleChargesOnceAndStopsAtEnding(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 10_000_000, "g1")
	e.mediaFor(s, 10, "me-1")

	e.emit(id, e.phase("warming", 1, 0), "processing", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "failed", true)
	e.setNow(70)
	e.pass()
	if got := net(e.ledger(id)); got != ms(60) {
		t.Fatalf("open session accrues to now: %d", got)
	}

	// Hold inside ai_live is charged in full; its rows change nothing.
	e.emit(id, e.hold(3, 20, "cmd-hold", true), "processed", true)
	e.emit(id, e.hold(4, 50, "cmd-hold", false), "processed", true)
	e.setNow(100)
	e.pass()
	if got := net(e.ledger(id)); got != ms(90) {
		t.Fatalf("hold is billable: %d", got)
	}

	// CLOSING is charged; the charge stops exactly at phase:ending occurred_at.
	e.emit(id, e.phase("closing", 5, 200), "processed", true)
	e.emit(id, e.phase("ending", 6, 310), "processed", true)
	e.setNow(400)
	e.pass()
	if got := net(e.ledger(id)); got != ms(300) {
		t.Fatalf("charge must stop at ending: %d", got)
	}
	e.emit(id, e.terminal(7, 330, "normal_end"), "processed", true)
	e.setNow(5000)
	e.pass()
	if got := net(e.ledger(id)); got != ms(300) {
		t.Fatalf("nothing after terminal: %d", got)
	}
	entries := len(e.ledger(id))

	// replay and restart: nothing is added
	e.pass()
	e.build()
	e.pass()
	if _, err := e.settlement.Settle(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := len(e.ledger(id)); got != entries || net(e.ledger(id)) != ms(300) {
		t.Fatalf("replay/restart must add no entry: %d -> %d", entries, got)
	}
	if e.count(`SELECT count(*) FROM live_credit_session_meters WHERE tenant_id = $1 AND finalized_at IS NOT NULL`, s.TenantID) != 1 {
		t.Fatal("a closed session's meter is finalized")
	}

	// A late unusable report after settlement: an append-only adjustment credit, history unchanged.
	before := e.ledger(id)
	e.emit(id, e.unusableStart(8, 20, 100, "runtime"), "processed", true)
	e.emit(id, e.unusableEnd(9, 20, 140, "runtime"), "processed", true)
	e.pass()
	after := e.ledger(id)
	if len(after) != len(before)+1 || after[len(after)-1].Kind != "adjustment" || after[len(after)-1].Direction != "credit" ||
		after[len(after)-1].Reason != "late_evidence_correction" || after[len(after)-1].AmountMS != ms(40) {
		t.Fatalf("late unusable must append one correction credit: %+v", after)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("history changed at %d: %+v -> %+v", i, before[i], after[i])
		}
	}
	if got := net(after); got != ms(260) {
		t.Fatalf("net after correction: %d", got)
	}
	for _, db := range []string{"app", "admin"} {
		pool := e.app
		if db == "admin" {
			pool = e.admin
		}
		tx, _ := pool.Begin(context.Background())
		_, _ = tx.Exec(context.Background(), `SELECT set_config('app.current_tenant', $1, true)`, s.TenantID)
		if _, err := tx.Exec(context.Background(), `UPDATE live_credit_ledger_entries SET amount_ms = 1 WHERE tenant_id = $1`, s.TenantID); err == nil {
			t.Fatalf("%s: the append-only trigger must reject UPDATE", db)
		}
		_ = tx.Rollback(context.Background())
		tx, _ = pool.Begin(context.Background())
		_, _ = tx.Exec(context.Background(), `SELECT set_config('app.current_tenant', $1, true)`, s.TenantID)
		if _, err := tx.Exec(context.Background(), `DELETE FROM live_credit_ledger_entries WHERE tenant_id = $1`, s.TenantID); err == nil {
			t.Fatalf("%s: the append-only trigger must reject DELETE", db)
		}
		_ = tx.Rollback(context.Background())
	}
}

func TestSettlementSetupTimeAndCancelledSessionsCostNothing(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.mediaFor(s, 10, "me-1") // even with media evidence present
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.phase("ending", 2, 500), "processed", true) // cancelled before live
	e.emit(id, e.terminal(3, 505, "pre_live_cancel"), "processed", true)
	for _, now := range []int{100, 600, 100000} {
		e.setNow(now)
		e.pass()
	}
	if debits := e.count(`SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id = $1 AND entry_kind = 'usage'`, s.TenantID); debits != 0 {
		t.Fatalf("setup time and a pre-live cancel produce zero debits, got %d", debits)
	}
}

func TestSettlementCorroborationRules(t *testing.T) {
	t.Run("runtime row without API media evidence: no charge, audited after the wait", func(t *testing.T) {
		e := newLCEnv(t, nil)
		s := e.seedSession()
		e.grant(s.TenantID, 1_000_000, "g")
		e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
		e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
		e.setNow(100)
		e.pass()
		if len(e.ledger(s.LiveCreditIdentity)) != 0 {
			t.Fatal("no charge without the API-side evidence")
		}
		e.setNow(10 + 601)
		e.pass()
		e.pass()
		got := e.ledger(s.LiveCreditIdentity)
		if len(got) != 1 || got[0].Reason != "missing_corroboration" || got[0].AmountMS != 0 || got[0].Kind != "adjustment" {
			t.Fatalf("one zero-amount audit expected: %+v", got)
		}
	})
	t.Run("API media evidence without the runtime row: no charge", func(t *testing.T) {
		e := newLCEnv(t, nil)
		s := e.seedSession()
		e.grant(s.TenantID, 1_000_000, "g")
		e.mediaFor(s, 10, "me-1")
		e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
		e.setNow(100)
		e.pass()
		if len(e.ledger(s.LiveCreditIdentity)) != 0 {
			t.Fatal("no charge without the Runtime row")
		}
	})
	t.Run("mismatched media_evidence_id: no charge and an audit row at once", func(t *testing.T) {
		e := newLCEnv(t, nil)
		s := e.seedSession()
		e.grant(s.TenantID, 1_000_000, "g")
		e.mediaFor(s, 10, "me-API")
		e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
		e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-RUNTIME"), "processed", true)
		e.setNow(100)
		e.pass()
		got := e.ledger(s.LiveCreditIdentity)
		if len(got) != 1 || got[0].Reason != "media_evidence_mismatch" || got[0].AmountMS != 0 {
			t.Fatalf("mismatch must be audited with no charge: %+v", got)
		}
	})
	t.Run("billing start gated off: corroborated evidence still charges nothing", func(t *testing.T) {
		e := newLCEnv(t, func(c *usecase.LiveCreditConfig) { c.BillingStartEnabled = false })
		s := e.seedSession()
		e.grant(s.TenantID, 1_000_000, "g")
		e.mediaFor(s, 10, "me-1")
		e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
		e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
		e.emit(s.LiveCreditIdentity, e.terminal(3, 200, "normal_end"), "processed", true)
		e.setNow(300)
		e.pass()
		if len(e.ledger(s.LiveCreditIdentity)) != 0 {
			t.Fatal("LIVE_CREDIT_BILLING_START_ENABLED=false must charge nothing")
		}
	})
}

func TestSettlementUnusableFailureAndMediaIntervals(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	m10 := e.at(40)
	m20 := e.at(60)
	e.media.set(id, &domain.LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: e.at(10),
		Unusable: []domain.LiveCreditInterval{{Start: m10, End: &m20}}}) // media-sourced, behind the gate
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.unusableStart(3, 5, 20, "runtime"), "processed", true)
	e.emit(id, e.unusableEnd(4, 5, 30, "runtime"), "processed", true)
	e.emit(id, e.unusableStart(5, 8, 90, "runtime"), "processed", true) // left open at the terminal
	e.emit(id, e.terminal(6, 110, "execution_failed"), "processed", true)
	e.setNow(500)
	e.pass()
	// [10,110) = 100 s, minus runtime 20..30 (10 s), media 40..60 (20 s), open 90..end (20 s)
	if got := net(e.ledger(id)); got != ms(50) {
		t.Fatalf("unusable subtraction (runtime, media, open-at-terminal) and failure stop: %d", got)
	}
}

func TestSettlementSequenceGap(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 400_000, "g")
	e.mediaFor(s, 10, "me-1")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.terminal(4, 300, "normal_end"), "processed", true) // sequence 3 is missing
	e.setNow(400)
	e.pass()
	if got := net(e.ledger(id)); got != 0 {
		t.Fatalf("only the gap-free prefix settles: %d", got)
	}

	// Enforcement still uses the upper bound: the session accrued 290 s, so with 400 s granted only
	// 110 s are left and, after the 120 s closing reserve, nothing may be leased.
	dec, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: id, RequestKey: "lease-gap"})
	if err != nil {
		t.Fatal(err)
	}
	if dec.Granted {
		t.Fatalf("the unsettled gap must still count against the balance: %+v", dec)
	}
	e.setNow(400 + 601)
	e.pass()
	e.pass()
	audits := 0
	for _, r := range e.ledger(id) {
		if r.Reason == "unbilled_missing_evidence" && r.AmountMS == 0 {
			audits++
		}
	}
	if audits != 1 {
		t.Fatalf("an unresolved gap past the wait is one audited zero-amount adjustment: %+v", e.ledger(id))
	}

	// filling the gap settles the rest
	e.emit(id, e.phase("selling", 3, 20), "processed", true)
	e.pass()
	if got := net(e.ledger(id)); got != ms(290) {
		t.Fatalf("filling the gap settles the rest: %d", got)
	}
}

func TestVendorLedgerAndLiveCreditsAreSeparate(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 500_000, "g")
	// a vendor COGS usage row and an ai.usage.reported webhook for the same tenant
	var evt string
	if err := e.admin.QueryRow(context.Background(), `
INSERT INTO billing_usage_events (tenant_id, source_event_id, event_type, source_payload_hash, occurred_at)
VALUES ($1, 'vendor-1', 'ai.usage.reported', repeat('c', 64), now()) RETURNING id::text`, s.TenantID).Scan(&evt); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO billing_usage_ledger_entries (tenant_id, usage_event_id, source_event_id, usage_type, quantity, unit, billable_quantity, idempotency_key, occurred_at)
		VALUES ($1, $2, 'vendor-1', 'tokens', 9999999, 'token', 9999999, 'vendor-key', now())`, s.TenantID, evt)
	e.emitRow(id, e.phase("warming", 1, 0), "processed", true, "ai.usage.reported", "ai_runtime", time.Time{})
	e.pass()
	if e.count(`SELECT count(*) FROM live_credit_evidence_intake`) != 0 {
		t.Fatal("a vendor ai.usage.reported row is never Live Credit evidence")
	}
	sum, err := e.leases.Summary(context.Background(), s.TenantID)
	if err != nil || sum.BalanceMS != 500_000 || sum.UsedMS != 0 {
		t.Fatalf("vendor rows must not move the Live Credit balance: %+v %v", sum, err)
	}
	// and the reverse: Live Credit activity writes no vendor row
	if e.count(`SELECT count(*) FROM billing_usage_ledger_entries WHERE tenant_id = $1`, s.TenantID) != 1 {
		t.Fatal("Live Credits must not write the vendor ledger")
	}
}

// ---- S4: leases, grants, summary --------------------------------------------------------------

func TestGrantWithBasisIsIdempotentPerBasisAndConflictsOnADifferentOne(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	in := usecase.GrantInput{TenantID: s.TenantID, AmountMS: 60_000, Actor: "system:payment", Reason: "plan purchase",
		Key: "order:o1", BasisSource: usecase.GrantSourcePurchase, BasisRef: "o1"}
	bal, replayed, err := e.leases.GrantWithBasis(ctx, in)
	if err != nil || bal != 60_000 || replayed {
		t.Fatalf("%d %v %v", bal, replayed, err)
	}
	bal, replayed, err = e.leases.GrantWithBasis(ctx, in)
	if err != nil || bal != 60_000 || !replayed {
		t.Fatalf("a retry must not grant twice: %d %v %v", bal, replayed, err)
	}
	other := in
	other.BasisRef = "o2"
	if _, _, err = e.leases.GrantWithBasis(ctx, other); !errors.Is(err, usecase.ErrLiveCreditConflict) {
		t.Fatalf("the same key with another basis reference conflicts: %v", err)
	}
	asTest := in
	asTest.BasisSource, asTest.BasisRef = usecase.GrantSourceTest, ""
	if _, _, err = e.leases.GrantWithBasis(ctx, asTest); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
		t.Fatalf("a test grant cannot reuse a purchase key namespace: %v", err)
	}
	if bal, _, err = e.leases.GrantWithBasis(ctx, usecase.GrantInput{TenantID: s.TenantID, AmountMS: 30_000, Actor: "ops:anh", Reason: "tester",
		Key: "admin:c1", BasisSource: usecase.GrantSourceAdmin, BasisRef: "c1"}); err != nil || bal != 90_000 {
		t.Fatalf("an admin grant is a separate key namespace: %d %v", bal, err)
	}
}

func TestGrantIsAuditableAndIdempotent(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	bal, replayed, err := e.leases.Grant(ctx, s.TenantID, 100_000, "ops:anh", "dev test credit", "k1")
	if err != nil || bal != 100_000 || replayed {
		t.Fatalf("%d %v %v", bal, replayed, err)
	}
	bal, replayed, err = e.leases.Grant(ctx, s.TenantID, 100_000, "ops:anh", "dev test credit", "k1")
	if err != nil || bal != 100_000 || !replayed {
		t.Fatalf("a retry must not grant twice: %d %v %v", bal, replayed, err)
	}
	if _, _, err = e.leases.Grant(ctx, s.TenantID, 200_000, "ops:anh", "dev test credit", "k1"); !errors.Is(err, usecase.ErrLiveCreditConflict) {
		t.Fatalf("a reused key with other content conflicts: %v", err)
	}
	for _, bad := range []struct {
		amount             int64
		actor, reason, key string
	}{{0, "a", "r", "k"}, {-5, "a", "r", "k"}, {1000, "", "r", "k"}, {1000, "a", "", "k"}, {1000, "a", "r", ""}} {
		if _, _, err := e.leases.Grant(ctx, s.TenantID, bad.amount, bad.actor, bad.reason, bad.key); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
			t.Fatalf("%+v must be refused: %v", bad, err)
		}
	}
	var actor, reason, kind string
	if err := e.admin.QueryRow(ctx, `SELECT actor_id, reason_code, entry_kind FROM live_credit_ledger_entries WHERE tenant_id = $1`, s.TenantID).Scan(&actor, &reason, &kind); err != nil ||
		actor != "ops:anh" || reason != "dev test credit" || kind != "grant" {
		t.Fatalf("the grant records its actor and reason: %s %s %s %v", actor, reason, kind, err)
	}
}

func TestLeaseIssueRenewExhaustAndNoRenewalAfterExpiry(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	ctx := context.Background()
	lease := func(key string, final bool) usecase.LeaseDecision {
		t.Helper()
		d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: id, RequestKey: key, Final: final})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	// zero entitlement pre-live: denied, nothing charged
	if d := lease("l0", false); d.Granted || d.Reason != usecase.LeaseDeniedExhausted {
		t.Fatalf("zero entitlement must be denied: %+v", d)
	}
	if len(e.ledger(id)) != 0 {
		t.Fatal("a denied lease charges nothing")
	}
	var stop string
	_ = e.admin.QueryRow(ctx, `SELECT stop_state FROM live_credit_session_meters WHERE tenant_id = $1`, s.TenantID).Scan(&stop)
	if stop != "entitlement_exhausted" {
		t.Fatalf("the summary must show the stop reason: %q", stop)
	}

	e.grant(s.TenantID, 300_000, "g")
	d1 := lease("l1", false)
	if !d1.Granted || d1.Lease.Sequence != 1 || d1.Lease.GrantedMS != 60000 || !d1.Lease.GrantedUntil.Equal(e.at(0).Add(60*time.Second)) {
		t.Fatalf("first lease: %+v", d1)
	}
	if again := lease("l1", false); !again.Replayed || again.Lease.LeaseID != d1.Lease.LeaseID {
		t.Fatalf("a retried request key returns the same lease: %+v", again)
	}
	e.setNow(30)
	d2 := lease("l2", false)
	if !d2.Granted || d2.Lease.Sequence != 2 || e.count(`SELECT count(*) FROM live_credit_leases WHERE status = 'active' AND tenant_id = $1`, s.TenantID) != 1 {
		t.Fatalf("renewal supersedes the earlier lease: %+v", d2)
	}

	// restart mid-session: the next lease continues from the durable rows
	e.build()
	e.setNow(60)
	d3 := lease("l3", false)
	if !d3.Granted || d3.Lease.Sequence != 3 {
		t.Fatalf("restart must resume from durable lease rows: %+v", d3)
	}

	// the final lease covers closing_reserve (+ grace cap 0) and cannot be renewed
	e.setNow(90)
	fin := lease("lf", true)
	if !fin.Granted || !fin.Lease.Final || fin.Lease.GrantedMS != 120000 {
		t.Fatalf("final lease: %+v", fin)
	}
	if d := lease("lf2", false); d.Granted || d.Reason != usecase.LeaseDeniedFinal {
		t.Fatalf("no renewal after the final lease: %+v", d)
	}

	// no renewal after expiry, and the charge never runs past the last lease
	e.mediaFor(s, 10, "me-1")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.setNow(90 + 120 + 1000) // far past the final lease, with no terminal evidence
	e.pass()
	if got := net(e.ledger(id)); got != ms(90+120-10) {
		t.Fatalf("nothing is charged after lease expiry: %d", got)
	}
	var billed int64
	_ = e.admin.QueryRow(ctx, `SELECT billed_ms_total FROM live_credit_session_meters WHERE tenant_id = $1`, s.TenantID).Scan(&billed)
	if billed != ms(200) {
		t.Fatalf("meter: %d", billed)
	}
}

func TestLeaseRenewalIsRefusedAfterTheLeaseExpired(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	ctx := context.Background()
	if d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "a"}); err != nil || !d.Granted {
		t.Fatalf("%+v %v", d, err)
	}
	// The session went live inside the lease: live time passed, so a lapsed lease is final.
	e.mediaFor(s, 10, "me-1")
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
	e.pass()
	e.setNow(61)
	d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "b"})
	if err != nil || d.Granted || d.Reason != usecase.LeaseDeniedExpired {
		t.Fatalf("a lapsed lease is never renewed (the Runtime has stopped): %+v %v", d, err)
	}
}

// An unused first lease (granted, then the Runtime push failed, start never sent) must not wedge
// the READY session: after it lapses a fresh lease is issued, the lapsed row stays as history.
func TestLeaseUnusedFirstLeaseDoesNotWedgeAReadySession(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	ctx := context.Background()
	first, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "a"})
	if err != nil || !first.Granted {
		t.Fatalf("%+v %v", first, err)
	}
	e.setNow(61) // lapsed, never started
	d, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "b"})
	if err != nil || !d.Granted || d.Lease.Sequence != 2 {
		t.Fatalf("a never-started session gets a fresh lease: %+v %v", d, err)
	}
	if got := e.count(`SELECT count(*) FROM live_credit_leases WHERE tenant_id = $1 AND status = 'expired'`, s.TenantID); got != 1 {
		t.Fatalf("the lapsed lease stays as an expired history row: %d", got)
	}
	if got := e.count(`SELECT count(*) FROM live_credit_leases WHERE tenant_id = $1 AND status = 'active'`, s.TenantID); got != 1 {
		t.Fatalf("exactly one active lease: %d", got)
	}
	if len(e.ledger(s.LiveCreditIdentity)) != 0 {
		t.Fatal("an unused lease charges nothing")
	}
}

func TestLeaseStaleIdentityIsRefused(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "g")
	ctx := context.Background()
	for name, mutate := range map[string]func(*domain.LiveCreditIdentity){
		"stale generation": func(i *domain.LiveCreditIdentity) { i.Generation = "old" },
		"other session":    func(i *domain.LiveCreditIdentity) { i.BusinessSessionID = uuid.NewString() },
		"unknown runtime":  func(i *domain.LiveCreditIdentity) { i.RuntimeSessionID = "rt-none" },
		"foreign tenant":   func(i *domain.LiveCreditIdentity) { i.TenantID = uuid.NewString() },
	} {
		id := s.LiveCreditIdentity
		mutate(&id)
		if _, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: id, RequestKey: "k-" + name}); !errors.Is(err, usecase.ErrLiveCreditStale) {
			t.Fatalf("%s must be stale: %v", name, err)
		}
	}
	if _, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: ""}); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
		t.Fatalf("an empty request key is invalid: %v", err)
	}
	if e.count(`SELECT count(*) FROM live_credit_leases`) != 0 {
		t.Fatal("a stale identity never gets a lease")
	}
}

func TestConcurrentSessionsOfOneTenantCannotOverspend(t *testing.T) {
	e := newLCEnv(t, func(c *usecase.LiveCreditConfig) { c.LeaseMS = 100_000; c.ClosingReserveMS = 10_000 })
	first := e.seedSession()
	e.grant(first.TenantID, 150_000, "g")
	sessions := []lcSession{first}
	for i := 0; i < 5; i++ {
		sessions = append(sessions, e.seedSecondSession(first))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var granted, grantedMS int64
	for i, s := range sessions {
		wg.Add(1)
		go func(i int, s lcSession) {
			defer wg.Done()
			d, err := e.leases.IssueLease(context.Background(), usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "c-" + s.BusinessSessionID})
			if err != nil {
				t.Error(err)
				return
			}
			if d.Granted {
				mu.Lock()
				granted++
				grantedMS += d.Lease.GrantedMS
				mu.Unlock()
			}
		}(i, s)
	}
	wg.Wait()
	// available 150 s, reserve 10 s each: the first lease takes min(100, 140) = 100 s, the next
	// min(100, 50-10) = 40 s, and the rest are denied. The sum never exceeds the balance.
	if grantedMS > 150_000 || granted < 1 {
		t.Fatalf("concurrent sessions overspent: %d leases, %d ms of 150000", granted, grantedMS)
	}
	if granted != 2 || grantedMS != 140_000 {
		t.Fatalf("expected the serialized outcome 100000+40000, got %d leases, %d ms", granted, grantedMS)
	}
}

func TestSummaryAndTenantIsolation(t *testing.T) {
	e := newLCEnv(t, nil)
	a := e.seedSession()
	b := e.seedSession()
	e.grant(a.TenantID, 400_000, "ga")
	e.grant(b.TenantID, 700_000, "gb")
	e.mediaFor(a, 10, "me-1")
	e.emit(a.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(a.LiveCreditIdentity, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(a.LiveCreditIdentity, e.terminal(3, 70, "normal_end"), "processed", true)
	e.setNow(100)
	e.pass()
	ctx := context.Background()
	sa, err := e.leases.Summary(ctx, a.TenantID)
	if err != nil || sa.GrantedMS != 400_000 || sa.UsedMS != ms(60) || sa.BalanceMS != 400_000-ms(60) || len(sa.Sessions) != 1 || sa.Sessions[0].BilledMS != ms(60) {
		t.Fatalf("summary A: %+v %v", sa, err)
	}
	sb, err := e.leases.Summary(ctx, b.TenantID)
	if err != nil || sb.BalanceMS != 700_000 || len(sb.Sessions) != 0 || sb.LastAdjustment != nil {
		t.Fatalf("tenant B must see none of A's rows: %+v %v", sb, err)
	}
	// RLS: the app role sees nothing without a tenant, and nothing of A under B.
	for _, table := range []string{"live_credit_ledger_entries", "live_credit_session_meters", "live_credit_leases"} {
		var n int
		if err := e.app.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s without a tenant context must be empty for a non-bypass role: %d %v", table, n, err)
		}
	}
	tx, _ := e.app.Begin(ctx)
	defer tx.Rollback(ctx)
	_, _ = tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, b.TenantID)
	var n int
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id = $1`, a.TenantID).Scan(&n)
	if n != 0 {
		t.Fatalf("tenant B context must not read tenant A's ledger: %d", n)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key)
		VALUES ($1, 'grant', 'credit', 5, 'x', 'x', 'cross')`, a.TenantID); err == nil {
		t.Fatal("tenant B context must not insert into tenant A")
	}
}

func TestLedgerShapeConstraints(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	for name, sql := range map[string]string{
		"grant without actor":       `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, idempotency_key) VALUES ($1, 'grant', 'credit', 5, 'r', 'k1')`,
		"grant as a debit":          `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key) VALUES ($1, 'grant', 'debit', 5, 'r', 'a', 'k2')`,
		"negative amount":           `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key) VALUES ($1, 'grant', 'credit', -5, 'r', 'a', 'k3')`,
		"usage without a session":   `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, idempotency_key) VALUES ($1, 'usage', 'debit', 5, 'k4')`,
		"zero usage":                `INSERT INTO live_credit_ledger_entries (tenant_id, business_session_id, runtime_session_id, generation, entry_kind, direction, amount_ms, idempotency_key) VALUES ($1, 'b', 'r', 'g', 'usage', 'debit', 0, 'k5')`,
		"adjustment without reason": `INSERT INTO live_credit_ledger_entries (tenant_id, business_session_id, runtime_session_id, generation, entry_kind, direction, amount_ms, idempotency_key) VALUES ($1, 'b', 'r', 'g', 'adjustment', 'credit', 0, 'k6')`,
	} {
		tx, _ := e.app.Begin(ctx)
		_, _ = tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, s.TenantID)
		if _, err := tx.Exec(ctx, sql, s.TenantID); err == nil {
			t.Fatalf("%s must violate a ledger constraint", name)
		}
		_ = tx.Rollback(ctx)
	}
}

// ---- gated: the real MediaEvidence source (010 projection) ------------------------------------

func TestPostgresMediaEvidenceSourceReadsTheProjection(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	other := e.seedSession()
	mediaID := "me-pg-" + uuid.NewString()
	e.exec(`INSERT INTO p0_media_sessions (tenant_id, stream_session_id, runtime_session_id, generation, state, readiness_id, media_evidence_id, first_broadcast_at, opening_turn_id, media_utterance_id, egress_id)
		VALUES ($1, $2, $3, $4, 'broadcast_evidenced', 'r1', $6, $5, 'turn-1', 'utt-1', 'eg-1')`, s.TenantID, s.BusinessSessionID, s.RuntimeSessionID, s.Generation, e.at(10), mediaID)
	e.exec(`INSERT INTO p0_media_health_intervals (tenant_id, stream_session_id, generation, source, reason, started_at, ended_at)
		VALUES ($1, $2, $3, 'media', 'egress_down', $4, $5), ($1, $2, $3, 'platform', 'ingest_down', $6, NULL)`, s.TenantID, s.BusinessSessionID, s.Generation, e.at(40), e.at(60), e.at(90))
	e.exec(`UPDATE p0_media_sessions SET media_last_ok_at = $2, platform_last_ok_at = $3 WHERE tenant_id = $1`, s.TenantID, e.at(100), e.at(105))
	ctx := context.Background()
	got, err := e.repo.MediaEvidence(ctx, s.LiveCreditIdentity)
	if err == nil && got != nil && (len(got.MediaOKAt) != 1 || !got.MediaOKAt[0].Equal(e.at(100)) || len(got.PlatformOKAt) != 1 || !got.PlatformOKAt[0].Equal(e.at(105))) {
		t.Fatalf("the last ok observations must be read from the projection: %+v", got)
	}
	if err != nil || got == nil || got.MediaEvidenceID != mediaID || !got.FirstBroadcastAt.Equal(e.at(10)) || len(got.Unusable) != 2 || got.Unusable[0].End == nil || got.Unusable[1].End != nil {
		t.Fatalf("projection read: %+v %v", got, err)
	}
	if none, err := e.repo.MediaEvidence(ctx, other.LiveCreditIdentity); err != nil || none != nil {
		t.Fatalf("a session without evidence has none: %+v %v", none, err)
	}
	crossTenant := s.LiveCreditIdentity
	crossTenant.TenantID = other.TenantID
	if none, err := e.repo.MediaEvidence(ctx, crossTenant); err != nil || none != nil {
		t.Fatalf("another tenant must not read this tenant's media evidence: %+v %v", none, err)
	}

	// end to end with the real source: corroborated evidence is charged through the 010 projection
	real := usecase.NewLiveCreditSettlement(e.repo, e.repo, e.cfg, func() time.Time { return e.at(200) })
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 10, mediaID), "processed", true)
	e.emit(s.LiveCreditIdentity, e.terminal(3, 110, "normal_end"), "processed", true)
	e.pass() // fake media double has nothing: gated by corroboration, no charge
	if _, err := real.Settle(ctx, s.LiveCreditIdentity); err != nil {
		t.Fatal(err)
	}
	// [10,110) = 100 s, minus media 40..60 (20 s), minus platform 90..end (20 s)
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(60) {
		t.Fatalf("real 010 projection charge: %d", got)
	}
}
