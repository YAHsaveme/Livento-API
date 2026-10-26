package usecase_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

func settleSegments(e *lcEnv, id domain.LiveCreditIdentity, windows ...domain.LiveCreditWindow) error {
	return e.repo.InTenantTx(context.Background(), id.TenantID, func(tx usecase.LiveCreditTx) error {
		tx.(interface{ SetCreditTime(time.Time) }).SetCreditTime(e.at(90000))
		return tx.(interface {
			SettleLots(context.Context, domain.LiveCreditIdentity, []domain.LiveCreditWindow) error
		}).SettleLots(context.Background(), id, windows)
	})
}

func TestPricingSegmentsConcurrentSessionsAndInterleavedLots(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	other := e.seedSecondSession(s)
	e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,actor_id,reason_code,idempotency_key) VALUES($1,'grant','credit',3600000,'admin','legacy','legacy')`, s.TenantID)
	for _, g := range []struct {
		key                string
		start, end, amount int
	}{{"a", 0, 20, 10}, {"b", 10, 40, 10}, {"c", 30, 50, 10}} {
		a, end := e.at(g.start), e.at(g.end)
		if _, _, err := e.leases.GrantWithBasis(context.Background(), usecase.GrantInput{TenantID: s.TenantID, AmountMS: ms(g.amount), Actor: "admin", Reason: "pack", Key: g.key, AvailableAt: &a, ExpiresAt: &end}); err != nil {
			t.Fatal(err)
		}
	}
	w := domain.LiveCreditWindow{Start: e.at(0), End: e.at(60)}
	if err := settleSegments(e, s.LiveCreditIdentity, w); err != nil {
		t.Fatal(err)
	}
	// Preserve b [10,20) and c [30,40), but return a and the two legacy ranges.
	windows := []domain.LiveCreditWindow{{Start: e.at(10), End: e.at(20)}, {Start: e.at(30), End: e.at(40)}}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- settleSegments(e, s.LiveCreditIdentity, windows...) }()
	go func() {
		defer wg.Done()
		errs <- settleSegments(e, other.LiveCreditIdentity, domain.LiveCreditWindow{Start: e.at(100), End: e.at(130)})
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for key, want := range map[string]int64{"legacy": 3570000, "grant:a": 10000, "grant:b": 0, "grant:c": 0} {
		var got int64
		if err := e.admin.QueryRow(context.Background(), `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key=$2`, s.TenantID, key).Scan(&got); err != nil || got != want {
			t.Fatalf("%s got=%d want=%d err=%v", key, got, want, err)
		}
	}
	if err := settleSegments(e, s.LiveCreditIdentity, windows...); err != nil {
		t.Fatal(err)
	}
	var bad int
	if err := e.admin.QueryRow(context.Background(), `SELECT count(*) FROM live_credit_lot_allocations a WHERE tenant_id=$1 AND amount_ms<>(SELECT coalesce(sum(amount_ms),0) FROM live_credit_lot_allocation_segments s WHERE (s.tenant_id,s.business_session_id,s.runtime_session_id,s.generation,s.lot_id)=(a.tenant_id,a.business_session_id,a.runtime_session_id,a.generation,a.lot_id))`, s.TenantID).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("aggregate/segments mismatch=%d err=%v", bad, err)
	}
}

func TestPricingSegmentsLateCorrectionKeepsOriginalLot(t *testing.T) {
	for _, tc := range []struct {
		name         string
		windows      [][2]int
		legacy, pack int64
	}{
		{"remove_first", [][2]int{{1800, 3600}}, 1800000, 1800000},
		{"remove_middle", [][2]int{{0, 900}, {2700, 3600}}, 2700000, 900000},
		{"remove_last", [][2]int{{0, 1800}}, 3600000, 0},
		{"remove_all", nil, 3600000, 1800000},
		{"extend_after_expiry", [][2]int{{0, 3600}, {86400, 87000}}, 1200000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLCEnv(t, nil)
			s := e.seedSession()
			e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,actor_id,reason_code,idempotency_key) VALUES($1,'grant','credit',3600000,'admin','legacy','legacy')`, s.TenantID)
			a, end := e.at(0), e.at(86400)
			if _, _, err := e.leases.GrantWithBasis(context.Background(), usecase.GrantInput{TenantID: s.TenantID, AmountMS: 1800000, Actor: "admin", Reason: "day", Key: "day", AvailableAt: &a, ExpiresAt: &end}); err != nil {
				t.Fatal(err)
			}
			if err := settleSegments(e, s.LiveCreditIdentity, domain.LiveCreditWindow{Start: a, End: e.at(3600)}); err != nil {
				t.Fatal(err)
			}
			var windows []domain.LiveCreditWindow
			for _, w := range tc.windows {
				windows = append(windows, domain.LiveCreditWindow{Start: e.at(w[0]), End: e.at(w[1])})
			}
			for replay := 0; replay < 2; replay++ {
				if err := settleSegments(e, s.LiveCreditIdentity, windows...); err != nil {
					t.Fatal(err)
				}
				for key, want := range map[string]int64{"legacy": tc.legacy, "grant:day": tc.pack} {
					var got int64
					if err := e.admin.QueryRow(context.Background(), `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key=$2`, s.TenantID, key).Scan(&got); err != nil || got != want {
						t.Fatalf("%s remaining=%d want=%d err=%v", key, got, want, err)
					}
				}
				var spendable int64
				if err := e.admin.QueryRow(context.Background(), `SELECT sum(remaining_ms) FROM live_credit_lots WHERE tenant_id=$1 AND (expires_at IS NULL OR expires_at>$2)`, s.TenantID, e.at(90000)).Scan(&spendable); err != nil || spendable != tc.legacy {
					t.Fatalf("spendable=%d want=%d err=%v", spendable, tc.legacy, err)
				}
			}
		})
	}
}

func TestPricingSegmentsLedgerCorrectionAfterExpiry(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,actor_id,reason_code,idempotency_key) VALUES($1,'grant','credit',3600000,'admin','legacy','legacy')`, s.TenantID)
	a, end := e.at(0), e.at(86400)
	if _, _, err := e.leases.GrantWithBasis(ctx, usecase.GrantInput{TenantID: s.TenantID, AmountMS: 1800000, Actor: "admin", Reason: "day", Key: "day", AvailableAt: &a, ExpiresAt: &end}); err != nil {
		t.Fatal(err)
	}
	e.mediaFor(s, 0, "segment-media")
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 0, "segment-media"), "processed", true)
	e.emit(s.LiveCreditIdentity, e.phase("ending", 3, 3600), "processed", true)
	e.setNow(3600)
	e.pass()
	e.setNow(90000)
	e.emit(s.LiveCreditIdentity, e.unusableStart(4, 4, 0, "runtime"), "processed", true)
	e.emit(s.LiveCreditIdentity, e.unusableEnd(5, 4, 1800, "runtime"), "processed", true)
	for i := 0; i < 2; i++ {
		e.pass()
		summary, err := e.leases.Summary(ctx, s.TenantID)
		if err != nil || summary.BalanceMS != 1800000 || summary.UsedMS != 1800000 {
			t.Fatalf("summary=%+v err=%v", summary, err)
		}
		var remaining int64
		if err := e.admin.QueryRow(ctx, `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='grant:day'`, s.TenantID).Scan(&remaining); err != nil || remaining != 1800000 {
			t.Fatalf("expired refund=%d err=%v", remaining, err)
		}
		var delta int64
		if err := e.admin.QueryRow(ctx, `SELECT (SELECT sum(remaining_ms) FROM live_credit_lots WHERE tenant_id=$1)-(SELECT sum(CASE direction WHEN 'credit' THEN amount_ms ELSE -amount_ms END) FROM live_credit_ledger_entries WHERE tenant_id=$1)`, s.TenantID).Scan(&delta); err != nil || delta != 0 {
			t.Fatalf("ledger/lot difference=%d err=%v", delta, err)
		}
	}
}

func TestPricingSegmentsUnknownHistoricalAllocations(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 600000, "old")
	w := domain.LiveCreditWindow{Start: e.at(0), End: e.at(60)}
	if err := settleSegments(e, s.LiveCreditIdentity, w); err != nil {
		t.Fatal(err)
	}
	// A pre-090 session has aggregate allocation but no trustworthy time ranges.
	e.exec(`UPDATE live_credit_lot_sessions SET segment_tracking=false WHERE tenant_id=$1`, s.TenantID)
	e.exec(`DELETE FROM live_credit_lot_allocation_segments WHERE tenant_id=$1`, s.TenantID)
	a, end := e.at(0), e.at(86400)
	if _, _, err := e.leases.GrantWithBasis(context.Background(), usecase.GrantInput{TenantID: s.TenantID, AmountMS: 600000, Actor: "admin", Reason: "day", Key: "day", AvailableAt: &a, ExpiresAt: &end}); err != nil {
		t.Fatal(err)
	}
	for _, endSec := range []int{60, 30, 30, 90} {
		if err := settleSegments(e, s.LiveCreditIdentity, domain.LiveCreditWindow{Start: e.at(0), End: e.at(endSec)}); err != nil {
			t.Fatal(err)
		}
		// Already-paid time remains on the old unlimited grant; only growth can use the pack.
		want := int64(600000)
		if endSec == 90 {
			want -= 60000
		}
		var got int64
		if err := e.admin.QueryRow(context.Background(), `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='grant:day'`, s.TenantID).Scan(&got); err != nil || got != want {
			t.Fatalf("end=%d pack=%d want=%d err=%v", endSec, got, want, err)
		}
		if n := e.count(`SELECT count(*) FROM live_credit_lot_allocation_segments WHERE tenant_id=$1`, s.TenantID); n != 0 {
			t.Fatalf("invented %d historical segments", n)
		}
	}
}

func TestPricingSegmentsPreRolloutBaseline(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,actor_id,reason_code,idempotency_key) VALUES($1,'grant','credit',600000,'admin','legacy','legacy')`, s.TenantID)
	e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,idempotency_key) VALUES($1,$2,$3,$4,'usage','debit',60000,'old-usage')`, s.TenantID, s.BusinessSessionID, s.RuntimeSessionID, s.Generation)
	e.exec(`INSERT INTO live_credit_session_meters(tenant_id,business_session_id,runtime_session_id,generation,billed_ms_total) VALUES($1,$2,$3,$4,60000)`, s.TenantID, s.BusinessSessionID, s.RuntimeSessionID, s.Generation)
	for _, endSec := range []int{60, 30, 30, 90} {
		if err := settleSegments(e, s.LiveCreditIdentity, domain.LiveCreditWindow{Start: e.at(0), End: e.at(endSec)}); err != nil {
			t.Fatal(err)
		}
		var got int64
		if err := e.admin.QueryRow(context.Background(), `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='legacy'`, s.TenantID).Scan(&got); err != nil || got != 600000-ms(endSec) {
			t.Fatalf("end=%d legacy=%d err=%v", endSec, got, err)
		}
	}
}

func TestPricingSegmentsMigrationAndTenantIsolation(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 600000, "migration")
	w := domain.LiveCreditWindow{Start: e.at(0), End: e.at(60)}
	if err := settleSegments(e, s.LiveCreditIdentity, w); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"000090_credit_lot_segments.up.sql", "000090_credit_lot_segments.down.sql", "000090_credit_lot_segments.up.sql"} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.admin.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	if err := settleSegments(e, s.LiveCreditIdentity, w); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err := e.admin.QueryRow(ctx, `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='grant:migration'`, s.TenantID).Scan(&remaining); err != nil || remaining != 540000 {
		t.Fatalf("migration changed balance=%d err=%v", remaining, err)
	}
	other := e.seedSession()
	tx, err := e.app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true)`, other.TenantID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM live_credit_lot_allocation_segments WHERE tenant_id=$1`, s.TenantID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cross-tenant segments=%d err=%v", count, err)
	}
	var lot string
	if err := e.admin.QueryRow(ctx, `SELECT lot_id::text FROM live_credit_lot_allocation_segments WHERE tenant_id=$1`, s.TenantID).Scan(&lot); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO live_credit_lot_allocation_segments(tenant_id,business_session_id,runtime_session_id,generation,lot_id,start_at,end_at,amount_ms) VALUES($1,$2,$3,$4,$5,$6,$7,1000)`, s.TenantID, s.BusinessSessionID, s.RuntimeSessionID, s.Generation, lot, e.at(100), e.at(101)); err == nil {
		t.Fatal("cross-tenant segment insert accepted")
	}
}

func TestPricingSegmentsMissingProvenanceFailsWithoutChangingMoney(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 600000, "provenance")
	w := domain.LiveCreditWindow{Start: e.at(0), End: e.at(60)}
	if err := settleSegments(e, s.LiveCreditIdentity, w); err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM live_credit_lot_allocation_segments WHERE tenant_id=$1`, s.TenantID)
	if err := settleSegments(e, s.LiveCreditIdentity, w); err == nil {
		t.Fatal("missing provenance must fail closed")
	}
	var remaining int64
	if err := e.admin.QueryRow(context.Background(), `SELECT sum(remaining_ms) FROM live_credit_lots WHERE tenant_id=$1`, s.TenantID).Scan(&remaining); err != nil || remaining != 540000 {
		t.Fatalf("failed settlement changed money=%d err=%v", remaining, err)
	}
}
