package repository

import (
	"context"
	"github.com/google/uuid"
	"os"
	"testing"
	"time"
)

func TestPricingMigrationIsIdempotentAndDoesNotOpenSales(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	old := e.plan("legacy-sale", 10000, intp(10))
	e.exec(`UPDATE service_plans SET product_kind='topup' WHERE id=$1`, old)
	if _, err = tx.Exec(ctx, `INSERT INTO live_credit_lot_accounts(tenant_id) VALUES($1);`, e.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO live_credit_lots(tenant_id,grant_key,granted_ms,remaining_ms,available_at,expires_at) VALUES($1,'retained',600000,123000,now(),now()+interval '1 day')`, e.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE service_plans SET is_active=false,checkout_enabled=false WHERE code IN ('day-30m','day-60m','week-420m','month-1800m')`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"000089_credit_packs_v1.up.sql", "000089_credit_packs_v1.down.sql", "000089_credit_packs_v1.up.sql", "000089_credit_packs_v1.up.sql"} {
		sql, err := os.ReadFile("../../../../migrations/" + path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	var active int
	var remaining int64
	if err = tx.QueryRow(ctx, `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='retained' AND expires_at IS NOT NULL`, e.tenant).Scan(&remaining); err != nil || remaining != 123000 {
		t.Fatalf("down/up lost purchased lot: %d %v", remaining, err)
	}
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE code IN ('day-30m','day-60m','week-420m','month-1800m') AND (is_active OR checkout_enabled)`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("new sales opened: %d %v", active, err)
	}
	var kept bool
	if err = tx.QueryRow(ctx, `SELECT is_active AND checkout_enabled FROM service_plans WHERE id=$1`, old).Scan(&kept); err != nil || !kept {
		t.Fatalf("old sales changed: %v %v", kept, err)
	}
}

func TestPricingCatalogAndFrozenExpiry(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	old := e.plan("old-topup", 10000, intp(10))
	e.exec(`UPDATE service_plans SET product_kind='topup' WHERE id=$1`, old)
	// Migration keeps the new catalog closed. The explicit, atomic activation
	// is safe to repeat and disables every previous topup, preserving orders.
	activation, err := os.ReadFile("../../../../scripts/activate-credit-packs-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		e.exec(string(activation))
	}
	var oldActive int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE product_kind='topup' AND code NOT IN ('day-30m','day-60m','week-420m','month-1800m') AND (is_active OR checkout_enabled)`).Scan(&oldActive); err != nil || oldActive != 0 {
		t.Fatalf("old active=%d err=%v", oldActive, err)
	}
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
