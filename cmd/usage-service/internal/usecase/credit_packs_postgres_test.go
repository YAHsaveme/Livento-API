package usecase_test

import (
	"context"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"testing"
	"time"
)

func TestPricingLotsFEFOExpiryDuringLiveAndCorrection(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	// A real pre-rollout grant must remain unlimited, and be spent last.
	e.exec(`INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,actor_id,reason_code,idempotency_key)
 VALUES($1,'grant','credit',600000,'admin','legacy','legacy')`, s.TenantID)
	start, dayEnd, weekEnd := e.at(0), e.at(30), e.at(300)
	grant := func(key string, end time.Time) {
		t.Helper()
		in := usecase.GrantInput{TenantID: s.TenantID, AmountMS: 600000, Actor: "admin", Reason: "pack", Key: key, AvailableAt: &start, ExpiresAt: &end}
		if _, replayed, err := e.leases.GrantWithBasis(ctx, in); err != nil || replayed {
			t.Fatalf("grant: %v %v", replayed, err)
		}
		if _, replayed, err := e.leases.GrantWithBasis(ctx, in); err != nil || !replayed {
			t.Fatalf("replay: %v %v", replayed, err)
		}
	}
	grant("week", weekEnd)
	grant("day", dayEnd)
	e.mediaFor(s, 0, "pack-media")
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 0), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 0, "pack-media"), "processed", true)
	e.setNow(60)
	e.pass()
	check := func(key string, want int64) {
		t.Helper()
		var got int64
		if err := e.admin.QueryRow(ctx, `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key=$2`, s.TenantID, key).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d want %d err %v", key, got, want, err)
		}
	}
	check("grant:day", 570000)
	check("grant:week", 570000)
	check("legacy", 600000)
	sum, err := e.leases.Summary(ctx, s.TenantID)
	if err != nil || sum.BalanceMS != 1170000 || len(sum.Lots) != 2 || sum.NearestExpiresAt == nil || !sum.NearestExpiresAt.Equal(weekEnd) {
		t.Fatalf("active balance: %+v %v", sum, err)
	}
	// Late unusable evidence refunds the original expired day lot, never unlimited credit.
	e.emit(s.LiveCreditIdentity, e.unusableStart(3, 3, 10, "runtime"), "processed", true)
	e.emit(s.LiveCreditIdentity, e.unusableEnd(4, 3, 20, "runtime"), "processed", true)
	e.pass()
	check("grant:day", 580000)
	check("grant:week", 570000)
	check("legacy", 600000)
	sum, err = e.leases.Summary(ctx, s.TenantID)
	if err != nil || sum.BalanceMS != 1170000 {
		t.Fatalf("expired refund changed spendable credit: %+v %v", sum, err)
	}
	e.setNow(300)
	sum, err = e.leases.Summary(ctx, s.TenantID)
	if err != nil || sum.BalanceMS != 600000 || sum.NearestExpiresAt != nil {
		t.Fatalf("expiry boundary: %+v %v", sum, err)
	}
}

func TestPricingExpiredLotsCannotPassGoLiveOrExtendLease(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	start, end := e.at(0), e.at(40)
	in := usecase.GrantInput{TenantID: s.TenantID, AmountMS: 600000, Actor: "admin", Reason: "trial", Key: "trial", AvailableAt: &start, ExpiresAt: &end}
	if _, _, err := e.leases.GrantWithBasis(ctx, in); err != nil {
		t.Fatal(err)
	}
	// Both gates agree: credit covers the reserve and the horizon covers the accept floor.
	if check, err := e.leases.GoLiveCheck(ctx, s.TenantID); err != nil || !check.Eligible {
		t.Fatalf("40-second horizon can start: %+v %v", check, err)
	}
	if decision, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "initial"}); err != nil || !decision.Granted || decision.Lease.GrantedMS != 40000 {
		t.Fatalf("expiry-bounded lease: %+v %v", decision, err)
	}
	e.setNow(26)
	if check, err := e.leases.GoLiveCheck(ctx, s.TenantID); err != nil || check.Eligible {
		t.Fatalf("14 seconds cannot meet accept floor: %+v %v", check, err)
	}
	e.setNow(40)
	if check, err := e.leases.GoLiveCheck(ctx, s.TenantID); err != nil || check.Eligible || check.AvailableMS != 0 {
		t.Fatalf("expired start: %+v %v", check, err)
	}
	if decision, err := e.leases.IssueLease(ctx, usecase.LeaseRequest{Identity: s.LiveCreditIdentity, RequestKey: "expired"}); err != nil || decision.Granted || decision.Reason != usecase.LeaseDeniedExhausted {
		t.Fatalf("expired lease: %+v %v", decision, err)
	}
}
