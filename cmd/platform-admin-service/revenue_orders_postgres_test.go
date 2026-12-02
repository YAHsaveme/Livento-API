package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRevenueOrdersListsOrdersNewestFirstWithFiltersAndMaskedCustomer(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, tenant, plan, topup := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	email := "orders-" + user[:8] + "@example-mail.test"
	exec(`INSERT INTO users(id,email,password_hash,full_name,created_at) VALUES($1,$2,'ORDERS_HASH','Orders Person','1995-01-01')`, user, email)
	exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES($1::uuid,'Orders Shop',$1::text,$2,'1995-01-01')`, tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role,joined_at) VALUES($1,$2,'owner','1995-01-01')`, tenant, user)
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES($1,'orders_plan','Plan',2000,2000,1)`, plan)
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months,product_kind,live_credit_minutes) VALUES($1,'orders_topup','Topup',3000,3000,0,'topup',60)`, topup)
	from := time.Date(1995, 1, 10, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	order := func(planID, status, grant, kind string, created time.Time) string {
		key := uuid.NewString()
		var paid any
		if status == "paid" {
			paid = created.Add(time.Minute + 123*time.Microsecond)
		}
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,credit_grant_status,product_kind,id) VALUES($1,$2,$3,'payos',$4,$4,3000,$5,$6,$7,$8,$9,$10,$11)`,
			tenant, user, planID, key, status, created.Add(15*time.Minute), created, paid, grant, kind, key)
		return key
	}
	order(plan, "paid", "none", "plan", from.Add(1*time.Hour))
	order(topup, "paid", "failed", "topup", from.Add(2*time.Hour))
	order(topup, "pending", "none", "topup", from.Add(3*time.Hour))
	order(plan, "expired", "none", "plan", from.Add(-time.Hour)) // outside the window
	refunded := order(plan, "paid", "none", "plan", from.Add(-time.Minute))
	exec(`INSERT INTO payment_order_refunds(order_id,tenant_id,amount_vnd,reason,operator,state,minutes_granted_ms,minutes_recovered_ms,photo_units_granted,video_units_granted,photo_units_recovered,video_units_recovered,completed_at)
		VALUES($1,$2,1000,'fixture','operator','refunded',0,0,0,0,0,0,$3)`, refunded, tenant, from.Add(time.Hour))
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	read := func(status, grant string) AdminRevenueOrdersResult {
		t.Helper()
		out, err := adminRevenueOrders(ctx, tx, businessQuery{From: from, To: to, Bucket: "day", Limit: 25, OrderStatus: status, CreditGrant: grant, ObservedAt: to})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	all := read("", "")
	if all.Total != 3 || len(all.Items) != 3 || all.Items[0].Status != "pending" || all.Items[2].Status != "paid" {
		t.Fatalf("window, count or newest-first order wrong: %+v", all)
	}
	first := all.Items[0]
	if first.ProductKind != "topup" || first.PlanCode != "orders_topup" || first.WorkspaceName == nil || *first.WorkspaceName != "Orders Shop" {
		t.Fatalf("order facts: %+v", first)
	}
	if first.CustomerEmail == nil || *first.CustomerEmail != *maskEmail(email) {
		t.Fatalf("customer must appear only masked, got %v", first.CustomerEmail)
	}
	if failed := read("", "failed"); failed.Total != 1 || failed.Items[0].CreditGrantStatus != "failed" || failed.Items[0].Status != "paid" {
		t.Fatalf("stuck-grant filter: %+v", failed)
	}
	if paid := read("paid", ""); paid.Total != 2 {
		t.Fatalf("status filter: %+v", paid)
	}
	if none := read("cancelled", ""); none.Total != 0 || len(none.Items) != 0 {
		t.Fatalf("empty result must be an empty list: %+v", none)
	}

	c := testConfig()
	repo := &revenueOrdersRouteRepo{read: func(ctx context.Context, q businessQuery) (AdminRevenueOrdersResult, error) {
		return adminRevenueOrders(ctx, tx, q)
	}}
	h := newHandler(c, repo, func() time.Time { return to })
	for _, tc := range []struct {
		filter string
		total  int64
	}{
		{"", 1},
		{"&order_status=pending", 0},
		{"&offset=1", 1},
		{"&order_id=" + uuid.NewString(), 0},
		{"&order_id=" + refunded, 1},
	} {
		w := request(h, "GET", adminPrefix+"revenue/orders?time_basis=paid_at&from=1995-01-10T00:00:00.000123Z&to=1995-01-10T00:00:01Z"+tc.filter, adminToken(t, c))
		var body AdminRevenueOrdersResult
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || body.TimeBasis != "paid_at" ||
			body.Total != tc.total || body.Items == nil || !body.Window.From.Equal(from.Add(123*time.Microsecond)) {
			t.Fatalf("paid response %q: %d %s (%v)", tc.filter, w.Code, w.Body.String(), err)
		}
		if tc.total == 0 || tc.filter == "&offset=1" {
			if len(body.Items) != 0 {
				t.Fatalf("expected empty page: %s", w.Body.String())
			}
			continue
		}
		if len(body.Items) != 1 {
			t.Fatalf("expected a single paid order: %s", w.Body.String())
		}
		item := body.Items[0]
		// The internal completed record is positive evidence of a recorded refund.
		if item.OrderID != refunded || item.PaidAt == nil || !item.PaidAt.Equal(from.Add(123*time.Microsecond)) ||
			item.RefundState == nil || *item.RefundState != "refunded" || item.RefundAmountVND == nil || *item.RefundAmountVND != 1000 {
			t.Fatalf("expected exact paid time and completed refund record: %s", w.Body.String())
		}
	}
}

func TestRevenueOrdersFiltersAreClosedEnums(t *testing.T) {
	for _, ok := range []string{"", "paid", "pending", "failed", "cancelled", "expired"} {
		if !revenueOrderStatuses[ok] {
			t.Fatalf("status %q should be allowed", ok)
		}
	}
	for _, bad := range []string{"PAID", "paid;", "x", "refunded"} {
		if revenueOrderStatuses[bad] || revenueOrderGrants[bad] {
			t.Fatalf("%q must be refused", bad)
		}
	}
}
