package repository

import (
	"context"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestPricingCatalogAndFrozenExpiry(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	packs, err := e.repo.ListActiveTopups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string][3]int64{"day-30m": {49000, 30, 86400}, "day-60m": {79000, 60, 86400}, "week-420m": {499000, 420, 604800}, "month-1800m": {1799000, 1800, 2592000}}
	for _, p := range packs {
		if want, ok := expected[p.Code]; ok {
			if p.AmountVND != want[0] || p.LiveCreditMinutes == nil || int64(*p.LiveCreditMinutes) != want[1] || p.CreditValiditySeconds == nil || *p.CreditValiditySeconds != want[2] {
				t.Fatalf("pack %+v", p)
			}
			delete(expected, p.Code)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("missing packs: %v", expected)
	}
	plan := e.plan("expiry", 49000, intp(30))
	e.exec(`UPDATE service_plans SET credit_validity_seconds=86400,product_kind='topup' WHERE id=$1`, plan)
	order := e.order(plan, "payos", uuid.NewString(), 49000, 30, time.Now())
	e.exec(`UPDATE service_plans SET credit_validity_seconds=2592000,is_active=false,checkout_enabled=false WHERE id=$1`, plan)
	first := e.apply(cb(order, "pricing-expiry", 0))
	second := e.apply(cb(order, "pricing-other-webhook", 0))
	if !first.Settled || second.Settled || first.Order.PaidAt == nil || first.Order.CreditValiditySeconds == nil || *first.Order.CreditValiditySeconds != 86400 {
		t.Fatalf("settlement/replay lost snapshot: %+v %+v", first, second)
	}
	if _, err := e.repo.GetPaymentOrder(ctx, e.tenant, order.ID); err != nil {
		t.Fatalf("inactive product lost historical order: %v", err)
	}
}
