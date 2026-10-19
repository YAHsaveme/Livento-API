package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestLatestOperationsPostgres(t *testing.T) {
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
	from := time.Date(1992, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	user, tenant, plan, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'private')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'private',$1::text,$2)`, tenant, user)
	for _, id := range []string{plan, other} {
		exec(`INSERT INTO service_plans(id,code,name,amount_vnd,billing_period_months) VALUES($1::uuid,'p'||replace($1::text,'-',''),'fixture',0,1)`, id)
	}
	// Mix providers, states, invalid paid evidence, settled non-paid rows,
	// excluded plan and both created-at boundaries. Paid breakdown is paid-time.
	for i, status := range []string{"pending", "failed", "cancelled", "expired", "paid", "paid", "paid", "pending", "pending", "pending", "paid"} {
		provider := "momo"
		if i%2 == 1 {
			provider = "payos"
		}
		grant := "none"
		if i == 0 {
			grant = "pending"
		}
		if i == 1 {
			grant = "failed"
		}
		created := from
		var paid, settled, reconciled any
		late := i == 4 || i == 5
		if i == 4 || i == 6 {
			paid = from.Add(time.Hour)
			settled = paid
		}
		if i == 6 {
			reconciled = paid
		}
		if i == 7 {
			settled = from.Add(time.Hour)
		}
		selectedPlan := plan
		if i == 8 {
			selectedPlan = other
		}
		if i == 9 {
			created = to
		}
		if i == 10 {
			created = from.Add(-time.Hour)
			paid = from.Add(time.Hour)
		}
		key := uuid.NewString()
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,settled_at,credit_grant_status,paid_after_expiry,last_reconciled_at) VALUES($1,$2,$3,$4,$5,$5,2000,$6,$7,$8,$9,$10,$11,$12,$13)`, tenant, user, selectedPlan, provider, key, status, to, created, paid, settled, grant, late, reconciled)
	}
	for i, status := range []string{"pending", "sending", "sent", "dead", "cancelled", "pending", "dead"} {
		created := from
		if i == 5 {
			created = from.Add(-time.Second)
		}
		if i == 6 {
			created = to
		}
		var sent, locked any
		if status == "sent" {
			sent = from
		}
		if status == "sending" {
			locked = to
		}
		exec(`INSERT INTO email_outbox(to_email,template,dedupe_key,payload,status,created_at,sent_at,locked_until) VALUES('private@invalid.test','fixture',$1,'{"secret":"private"}',$2,$3,$4,$5)`, uuid.NewString(), status, created, sent, locked)
	}
	exec(`ALTER TABLE public.payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`ALTER TABLE public.email_outbox FORCE ROW LEVEL SECURITY`)
	var owner, reader string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'platform_admin_read_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&owner, &reader); err != nil {
		t.Fatal(err)
	}
	assertA2ViewACL(t, ctx, tx, "platform_admin_email_outbox_v1", owner, reader)
	var unsafe bool
	if err := tx.QueryRow(ctx, `SELECT has_any_column_privilege($1,'public.email_outbox','SELECT') OR has_column_privilege($2,'public.email_outbox','to_email','SELECT') OR has_column_privilege($2,'public.email_outbox','payload','SELECT') OR has_table_privilege($2,'public.email_outbox','INSERT,UPDATE,DELETE')`, reader, owner).Scan(&unsafe); err != nil || unsafe {
		t.Fatalf("raw outbox ACL: %v %v", unsafe, err)
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: from, To: to, Bucket: "day", Limit: 100, Plan: "p" + strings.ReplaceAll(plan, "-", "")}
	rev, err := adminRevenue(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rev)
	var out struct {
		ByProvider []AdminRevenueGroup `json:"by_provider"`
		Operations map[string]int64    `json:"payment_operations"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int64{"unsettled_orders": 4, "credit_grant_pending": 1, "credit_grant_failed": 1, "paid_after_expiry": 1, "reconciled_orders": 1} {
		if got, ok := out.Operations[key]; !ok || got != want {
			t.Errorf("%s=%d present=%v want=%d", key, got, ok, want)
		}
	}
	if len(out.ByProvider) != 1 || out.ByProvider[0].ID != "momo" || out.ByProvider[0].PaidCount != 3 || out.ByProvider[0].RevenueVND != 6000 {
		t.Fatalf("paid provider evidence: %s", raw)
	}
	q.Plan = ""
	comm, err := adminCommunications(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(comm)
	for _, secret := range []string{"private", "to_email", "payload", "tenant_id", "recipient_user_id", "last_error", "dedupe_key"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("private communications field %s", secret)
		}
	}
	if comm.EmailOutbox.Pending == nil || *comm.EmailOutbox.Pending != 1 || comm.EmailOutbox.Dead == nil || *comm.EmailOutbox.Dead != 1 || comm.EmailOutbox.Sending == nil || *comm.EmailOutbox.Sending != 1 || comm.EmailOutbox.Sent == nil || *comm.EmailOutbox.Sent != 1 || comm.EmailOutbox.Cancelled == nil || *comm.EmailOutbox.Cancelled != 1 {
		t.Fatalf("counts: %s", b)
	}
	if comm.EmailOutbox.OldestPendingAt.Value == nil || !comm.EmailOutbox.OldestPendingAt.Value.Equal(from) || comm.EmailOutbox.OldestDeadAt.Value == nil || !comm.EmailOutbox.OldestDeadAt.Value.Equal(from) {
		t.Fatalf("oldest must stay inside created-at window: %s", b)
	}
	q.From = to
	q.To = to.Add(time.Hour)
	empty, err := adminCommunications(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	// The dead row at the previous exclusive upper bound now belongs here.
	if empty.EmailOutbox.Dead == nil || *empty.EmailOutbox.Dead != 1 || empty.EmailOutbox.Sent == nil || *empty.EmailOutbox.Sent != 0 || empty.EmailOutbox.OldestPendingAt.Availability != "available" {
		t.Fatalf("boundary/zero: %+v", empty)
	}
	exec(`RESET ROLE`)
	// Rollback removes only the new policy, projection and new column grants.
	exec(a2MigrationSQL(t, "000075_platform_admin_latest_operations.down.sql"))
	var columns []string
	if err := tx.QueryRow(ctx, `SELECT array_agg(attname::text ORDER BY attnum) FROM pg_attribute WHERE attrelid='public.platform_admin_revenue_v1'::regclass AND attnum>0 AND NOT attisdropped`).Scan(&columns); err != nil || strings.Join(columns, ", ") != a2Columns["platform_admin_revenue_v1"] {
		t.Fatalf("rollback revenue shape: %v %v", columns, err)
	}
	exec(a2MigrationSQL(t, "000075_platform_admin_latest_operations.up.sql"))
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	if _, err := adminCommunications(ctx, tx, q); err != nil {
		t.Fatal(err)
	}
}
