package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Round-2 review fixes (migration 000104): history on revoked lots stays resolvable, and intake serializes with the clawback.

func grantLotMS(t *testing.T, e *noticeEnv, key string, ms int64, now time.Time) string {
	t.Helper()
	repo := NewPostgresLiveCreditRepository(e.pool)
	err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: ms, ReasonCode: "order", ActorID: "system",
			IdempotencyKey: "grant:" + key, Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z", "expires_at": now.Add(48 * time.Hour).Format(time.RFC3339)}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var lot string
	if err := e.pool.QueryRow(context.Background(), `SELECT id::text FROM live_credit_lots WHERE tenant_id=$1 AND grant_key=$2`, e.tenant, "grant:"+key).Scan(&lot); err != nil {
		t.Fatal(err)
	}
	return lot
}

// A finalized session consumed 60 s from a purchased lot; the order is then refunded (lot emptied and revoked); late evidence corrects
// the session's billable time. Settlement must succeed in every case and must never put minutes back into the revoked lot.
func TestSettlementAgainstARevokedLotKeepsHistoryAndRestoresNothing(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second) // DB now() is the wall clock; never pin a calendar date
	for _, tc := range []struct {
		name     string
		windowMS int64 // billable time after the correction
	}{{"unchanged retained window", 60000}, {"partial shrink", 30000}, {"all usage removed", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newNoticeEnv(t, "")
			repo := NewPostgresLiveCreditRepository(e.pool)
			lot := grantLotMS(t, e, "order:rv", 600000, now)
			e.exec(`UPDATE live_credit_lots SET remaining_ms=540000 WHERE id=$1::uuid`, lot)
			e.exec(`INSERT INTO live_credit_lot_sessions(tenant_id,business_session_id,runtime_session_id,generation,segment_tracking) VALUES($1,'b','r','g',true)`, e.tenant)
			e.exec(`INSERT INTO live_credit_lot_allocations(tenant_id,business_session_id,runtime_session_id,generation,lot_id,amount_ms) VALUES($1,'b','r','g',$2::uuid,60000)`, e.tenant, lot)
			e.exec(`INSERT INTO live_credit_lot_allocation_segments(tenant_id,business_session_id,runtime_session_id,generation,lot_id,start_at,end_at,amount_ms) VALUES($1,'b','r','g',$2::uuid,$3,$4,60000)`,
				e.tenant, lot, now, now.Add(time.Minute))
			if got := minuteClawback(t, e, "order:rv", "refund:rv", now); got.RecoveredMS != 540000 {
				t.Fatalf("clawback: %+v", got)
			}
			var windows []domain.LiveCreditWindow
			if tc.windowMS > 0 {
				windows = []domain.LiveCreditWindow{{Start: now, End: now.Add(time.Duration(tc.windowMS) * time.Millisecond)}}
			}
			id := domain.LiveCreditIdentity{TenantID: e.tenant, BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
			settle := func() error {
				return repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
					return tx.(interface {
						SettleLots(context.Context, domain.LiveCreditIdentity, []domain.LiveCreditWindow) error
					}).SettleLots(context.Background(), id, windows)
				})
			}
			// Twice: the second pass reads the allocation the first one re-wrote for the revoked lot.
			for pass := 1; pass <= 2; pass++ {
				if err := settle(); err != nil {
					t.Fatalf("settlement pass %d must succeed against a revoked lot: %v", pass, err)
				}
				if rem, revoked := lotMS(t, e, "grant:order:rv"); rem != 0 || !revoked {
					t.Fatalf("pass %d: a revoked lot must stay empty: %d %v", pass, rem, revoked)
				}
				if got := countRows(t, e, `SELECT coalesce(sum(amount_ms),0) FROM live_credit_lot_allocations WHERE tenant_id=$1 AND lot_id=$2::uuid`, e.tenant, lot); got != tc.windowMS {
					t.Fatalf("pass %d: history on the revoked lot is %d ms, want %d", pass, got, tc.windowMS)
				}
				if got := countRows(t, e, `SELECT coalesce(sum(amount_ms),0) FROM live_credit_lot_allocation_segments WHERE tenant_id=$1 AND lot_id=$2::uuid`, e.tenant, lot); got != tc.windowMS {
					t.Fatalf("pass %d: segments on the revoked lot are %d ms, want %d", pass, got, tc.windowMS)
				}
			}
		})
	}
}

// Intake takes the tenant lock (lock order: tenant, then identity), so it cannot dirty a meter between the clawback's exposure read and
// the revocation. While the clawback holds the lock the intake waits; it commits only afterwards.
func TestIntakeWaitsForAClawbackThatAlreadyReadTheExposure(t *testing.T) {
	e := newNoticeEnv(t, "")
	now := time.Now().UTC().Truncate(time.Second) // DB now() is the wall clock; never pin a calendar date
	repo := NewPostgresLiveCreditRepository(e.pool)
	grantLotMS(t, e, "order:cc", 600000, now)
	id := domain.LiveCreditIdentity{TenantID: e.tenant, BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	// A settled, finalized meter: no exposure.
	e.exec(`INSERT INTO live_credit_session_meters(tenant_id,business_session_id,runtime_session_id,generation,finalized_at,needs_settle) VALUES($1,'b','r','g',now(),false)`, e.tenant)
	type intakeResult struct {
		status string
		err    error
	}
	done := make(chan intakeResult, 1)
	var clawed usecase.ClawbackResult
	err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		ctx := context.Background()
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		meters, err := tx.OpenTenantMeters(ctx) // the clawback's exposure read: clean
		if err != nil || len(meters) != 0 {
			t.Fatalf("fixture must be clean: %v %v", meters, err)
		}
		go func() {
			status, err := repo.RecordIntake(ctx, usecase.LiveCreditIntakeRecord{WebhookEventID: uuid.NewString(), TenantID: e.tenant,
				Parsed: &domain.ParsedLiveCreditEvidence{Identity: id, Evidence: domain.LiveCreditEvidence{Kind: "phase_changed", IntervalKind: "phase:warming", IntervalID: "ui:w",
					Boundary: "start", UsageSequence: 1, OccurredAt: now}}}, now)
			done <- intakeResult{status, err}
		}()
		select {
		case r := <-done:
			t.Fatalf("intake must wait for the tenant lock held by the clawback, but it finished: %+v", r)
		case <-time.After(500 * time.Millisecond):
		}
		out, err := tx.(usecase.LiveCreditClawbackTx).ClawbackLot(ctx, "order:cc", "refund:cc", "operator", "order_refund", now)
		clawed = out
		return err
	})
	if err != nil || clawed.RecoveredMS != 600000 {
		t.Fatalf("clawback: %+v %v", clawed, err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.status != usecase.IntakeAccepted {
			t.Fatalf("intake after the clawback: %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("intake never completed after the clawback released the lock")
	}
	if rem, revoked := lotMS(t, e, "grant:order:cc"); rem != 0 || !revoked {
		t.Fatalf("clawback result: %d %v", rem, revoked)
	}
	var dirty bool
	if err := e.pool.QueryRow(context.Background(), `SELECT needs_settle FROM live_credit_session_meters WHERE tenant_id=$1 AND business_session_id='b'`, e.tenant).Scan(&dirty); err != nil || !dirty {
		t.Fatalf("the accepted evidence dirties the meter after the clawback: %v %v", dirty, err)
	}
	// And the other order: evidence accepted first, so the next refund is refused until the meter is settled.
	if _, err := minuteClawbackErr(t, e, "order:cc", "refund:cc-2", now); !errors.Is(err, usecase.ErrTenantLiveSessionActive) {
		t.Fatalf("a dirty meter must refuse a new clawback: %v", err)
	}
}
