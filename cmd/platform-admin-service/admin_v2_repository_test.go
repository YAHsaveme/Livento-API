package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestA3LiteralSearch(t *testing.T) {
	if got := businessSearchPattern(` A%_\B `); got != `%a\%\_\\b%` {
		t.Fatalf("unsafe pattern: %q", got)
	}
}
func TestA3SafeSQL(t *testing.T) {
	b, err := os.ReadFile("admin_v2_repository.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(b)
	funnel, err := os.ReadFile("signup_payment.go")
	if err != nil {
		t.Fatal(err)
	}
	source += string(funnel)
	if strings.Contains(strings.ToUpper(source), "SELECT *") {
		t.Fatal("wildcard projection")
	}
	allowed := map[string]bool{}
	for _, v := range safeViews {
		allowed[v] = true
	}
	re := regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+public\.([a-z0-9_]+)`)
	matches := re.FindAllStringSubmatch(source, -1)
	if len(matches) < 5 {
		t.Fatal("missing safe queries")
	}
	for _, m := range matches {
		if !allowed[m[1]] {
			t.Fatalf("unsafe source %s", m[1])
		}
	}
	for _, raw := range []string{"public.users", "public.payment_orders", "public.customer_contact_profiles", "public.tenant_members", "public.service_plans", "public.customer_subscriptions", "public.platform_admin_audit "} {
		if strings.Contains(source, raw) {
			t.Fatalf("raw source %s", raw)
		}
	}
	if !strings.Contains(source, "pgx.RepeatableRead") || !strings.Contains(source, "pgx.ReadOnly") {
		t.Fatal("consistent read-only transactions missing")
	}
}
func TestA3PostgresRepository(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	user := uuid.NewString()
	plan := uuid.NewString()
	planCode := "a3_" + plan
	var tenants []string
	email := `a%_\` + user + "@invalid.test"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,email,password_hash,full_name,created_at) VALUES ($1,$2,'fixture','Literal %_\ name',$3)`, user, email, time.Now().Add(-time.Hour))
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,billing_period_months) VALUES ($1,$2,'A3 plan',0,1)`, plan, planCode)
	for i := 0; i < 2; i++ {
		id := uuid.NewString()
		tenants = append(tenants, id)
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES ($1::uuid,'A3 workspace',$1::text,$2)`, id, user)
		exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES ($1,$2,'owner')`, id, user)
		exec(`INSERT INTO customer_subscriptions(tenant_id,plan_id,status,provider) VALUES ($1,$2,'active','momo')`, id, plan)
	}
	// Invalid paid evidence and non-paid states must never inflate cash revenue.
	paidAt := time.Date(2001, 1, 2, 12, 0, 0, 0, time.UTC)
	for i, status := range []string{"paid", "paid", "paid", "pending", "failed", "cancelled", "expired"} {
		var paid any = paidAt.Format(time.RFC3339)
		if i == 1 {
			paid = nil
		}
		if i == 2 {
			paid = "infinity"
		}
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,$5,$6,$6,$7::text::timestamptz)`, tenants[0], user, plan, uuid.NewString(), status, paidAt, paid)
	}
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		exec("ALTER TABLE public." + table + " FORCE ROW LEVEL SECURITY")
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	now := time.Now().UTC()
	q := businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 100, Search: email}
	out, err := adminUsers(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 {
		t.Fatalf("literal email search: %+v", out)
	}
	u := out.Items[0]
	// Raw email search still matches, but the row carries only the masked form.
	if u.EmailMasked == nil || *u.EmailMasked != "a***@i***.test" || u.PhoneMasked != nil || u.EmailConsent != "unknown" || u.PhoneConsent != "unknown" || len(u.Workspaces) != 2 {
		t.Fatalf("canonical masked/missing-contact/multi-workspace: %+v", u)
	}
	if u.LastActivity.Availability != "unknown" || u.LastActivity.Reason == "" || u.AuthProvider.Availability != "unknown" {
		t.Fatalf("unverified activity/provider: %+v", u)
	}
	if len(u.Workspaces[0].Subscriptions) != 1 || u.Workspaces[0].Subscriptions[0].PlanCode != planCode {
		t.Fatal("typed plans lost")
	}
	encoded, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"password_hash", "google_id", "refresh_token", "checkout_url", "webhook_payload", email, user + "@"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("secret DTO field %s", secret)
		}
	}
	q.Limit = 1
	q.Offset = 1
	paged, err := adminUsers(ctx, tx, q)
	if err != nil || len(paged.Items) != 0 || paged.Total != 1 {
		t.Fatalf("pagination: %+v %v", paged, err)
	}
	q.Limit = 100
	q.Offset = 0
	q.Plan = planCode
	filtered, err := adminUsers(ctx, tx, q)
	if err != nil || len(filtered.Items) != 1 {
		t.Fatalf("plan filter: %+v %v", filtered, err)
	}
	merchants, err := adminMerchants(ctx, tx, q)
	if err != nil || merchants.Total != 2 || len(merchants.Items) != 2 {
		t.Fatalf("merchant directory: %+v %v", merchants, err)
	}
	q.Plan = ""
	q.Search = `literal %_\ name`
	out, err = adminUsers(ctx, tx, q)
	if err != nil || len(out.Items) != 1 {
		t.Fatalf("literal name search: %+v %v", out, err)
	}
	q.Search = ""
	q.From = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	q.To = q.From.Add(24 * time.Hour)
	rev, err := adminRevenue(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if rev.PaidRevenue.Availability != "available" || rev.PaidRevenue.Value == nil || *rev.PaidRevenue.Value != 0 || rev.PaidCount != 0 || rev.AOV.Value != nil || rev.AOV.Availability != "unknown" {
		t.Fatalf("measured zero: %+v", rev)
	}
	if rev.MRR.Availability != "unknown" || rev.ARR.Availability != "unknown" || rev.Refunds.Availability != "available" || rev.Refunds.Value == nil || *rev.Refunds.Value != 0 {
		t.Fatal("recurring metrics stay unverified; refunds are measured (zero here)")
	}
	q.From = paidAt.Add(-12 * time.Hour)
	q.To = q.From.Add(24 * time.Hour)
	q.Plan = planCode
	rev, err = adminRevenue(ctx, tx, q)
	if err != nil || rev.Transactions != 7 || rev.PaidCount != 1 || rev.PaidRevenue.Value == nil || *rev.PaidRevenue.Value != 2000 || rev.Pending != 1 || rev.Failed != 1 || rev.Cancelled != 1 || rev.Expired != 1 || len(rev.ByPlan) != 1 || len(rev.ByMerchant) != 1 {
		t.Fatalf("paid evidence: %+v %v", rev, err)
	}
	q.Plan = ""
	if _, err := adminOverview(ctx, tx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := adminMerchants(ctx, tx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := adminAuditSecurity(ctx, tx, q); err != nil {
		t.Fatal(err)
	}
	// Public wrapper proves its actual transaction settings on the restricted pool.
	_, err = businessRead(ctx, repo, q, func(ctx context.Context, tx pgx.Tx, q businessQuery) (bool, error) {
		var isolation, readOnly string
		if err := tx.QueryRow(ctx, `SHOW transaction_isolation`).Scan(&isolation); err != nil {
			return false, err
		}
		if err := tx.QueryRow(ctx, `SHOW transaction_read_only`).Scan(&readOnly); err != nil {
			return false, err
		}
		if isolation != "repeatable read" || readOnly != "on" {
			t.Fatalf("unsafe transaction %s %s", isolation, readOnly)
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q.Limit = 101
	if _, err := repo.AdminUsers(ctx, q); err == nil {
		t.Fatal("repository accepted unbounded query")
	}
}

func TestA3RepositoryBounds(t *testing.T) {
	p := &pgRepository{}
	now := time.Now().UTC()
	q := businessQuery{From: now.Add(-367 * 24 * time.Hour), To: now, Bucket: "day", Limit: 25}
	if _, err := p.AdminOverview(context.Background(), q); err == nil {
		t.Fatal("overview bounds")
	}
	if _, err := p.AdminUsers(context.Background(), q); err == nil {
		t.Fatal("users bounds")
	}
	if _, err := p.AdminRevenue(context.Background(), q); err == nil {
		t.Fatal("revenue bounds")
	}
	if _, err := p.AdminMerchants(context.Background(), q); err == nil {
		t.Fatal("merchants bounds")
	}
	if _, err := p.AdminAuditSecurity(context.Background(), q); err == nil {
		t.Fatal("audit bounds")
	}
}

// Regression: current plan belongs to a workspace, and only active subscriptions
// qualify. Historical orders retain their plan after subscription cancellation.
func TestA3PostgresCurrentPlanRegression(t *testing.T) {
	repo, admin := testPGRepo(t)
	_ = repo
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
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
	now := time.Now().UTC()
	created := now.Add(-time.Hour)
	pro, free, zero := uuid.NewString(), uuid.NewString(), uuid.NewString()
	proCode, freeCode, zeroCode := "a3_pro_"+pro, "a3_free_"+free, "a3_zero_"+zero
	for id, code := range map[string]string{pro: proCode, free: freeCode, zero: zeroCode} {
		exec(`INSERT INTO service_plans(id,code,name,amount_vnd,billing_period_months) VALUES ($1,$2,'A3 regression',0,1)`, id, code)
	}
	owner := uuid.NewString()
	addUser := func(id string) {
		exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'fixture',$3)`, id, id+"@invalid.test", created)
	}
	addWorkspace := func(user, plan, status string) string {
		id := uuid.NewString()
		exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1::uuid,'A3 regression',$1::text,$2,$3)`, id, user, created)
		exec(`INSERT INTO tenant_members(tenant_id,user_id,role,joined_at) VALUES ($1,$2,'owner',$3)`, id, user, created)
		exec(`INSERT INTO customer_subscriptions(tenant_id,plan_id,status,provider) VALUES ($1,$2,$3,'momo')`, id, plan, status)
		return id
	}
	addUser(owner)
	w1 := addWorkspace(owner, pro, "active")
	addWorkspace(owner, free, "active")
	inactiveUsers := map[string]string{}
	var cancelledUser, cancelledWorkspace string
	for _, status := range []string{"cancelled", "past_due", "expired"} {
		user := uuid.NewString()
		addUser(user)
		workspace := addWorkspace(user, pro, status)
		inactiveUsers[status] = user
		if status == "cancelled" {
			cancelledUser, cancelledWorkspace = user, workspace
		}
	}
	zeroUser := uuid.NewString()
	addUser(zeroUser)
	zeroWorkspace := addWorkspace(zeroUser, zero, "cancelled")
	orderAt := time.Date(2001, 1, 2, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,'paid',$5,$5,$5)`, cancelledWorkspace, cancelledUser, pro, uuid.NewString(), orderAt)
	// No paid aggregate exists for this known plan: safe subscription mapping must
	// still attribute its pending historical order and report measured zero.
	exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,'pending',$5,$5)`, zeroWorkspace, zeroUser, zero, uuid.NewString(), orderAt)
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		exec("ALTER TABLE public." + table + " FORCE ROW LEVEL SECURITY")
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 100, Plan: proCode}
	t.Run("same_owner_different_workspace_plans", func(t *testing.T) {
		selected := q
		selected.Search = owner + "@invalid.test"
		merchants, err := adminMerchants(ctx, tx, selected)
		if err != nil {
			t.Fatal(err)
		}
		if merchants.Total != 1 || len(merchants.Items) != 1 || merchants.Items[0].ID != w1 {
			t.Errorf("Pro must select only W1: %+v", merchants)
		}
		overview, err := adminOverview(ctx, tx, selected)
		if err != nil {
			t.Fatal(err)
		}
		if overview.TotalWorkspaces != 1 || overview.NewWorkspaces != 1 {
			t.Errorf("Pro workspace counts: %+v", overview)
		}
	})
	for status, user := range inactiveUsers {
		t.Run(status+"_excluded", func(t *testing.T) {
			selected := q
			selected.Search = user + "@invalid.test"
			users, err := adminUsers(ctx, tx, selected)
			if err != nil {
				t.Fatal(err)
			}
			if users.Total != 0 || len(users.Items) != 0 {
				t.Errorf("inactive plan customer included: %+v", users)
			}
			merchants, err := adminMerchants(ctx, tx, selected)
			if err != nil {
				t.Fatal(err)
			}
			if merchants.Total != 0 || len(merchants.Items) != 0 {
				t.Errorf("inactive plan workspace included: %+v", merchants)
			}
			overview, err := adminOverview(ctx, tx, selected)
			if err != nil {
				t.Fatal(err)
			}
			if overview.RegisteredUsers != 0 || overview.NewUsers != 0 || overview.TotalWorkspaces != 0 || overview.NewWorkspaces != 0 {
				t.Errorf("inactive plan overview included: %+v", overview)
			}
		})
	}
	t.Run("combined_active_plan_counts", func(t *testing.T) {
		users, err := adminUsers(ctx, tx, q)
		if err != nil {
			t.Fatal(err)
		}
		if users.Total != 1 || len(users.Items) != 1 || users.Items[0].ID != owner || len(users.Items[0].Workspaces) != 2 {
			t.Errorf("active Pro customer retains both workspaces: %+v", users)
		}
		merchants, err := adminMerchants(ctx, tx, q)
		if err != nil {
			t.Fatal(err)
		}
		if merchants.Total != 1 || len(merchants.Items) != 1 || merchants.Items[0].ID != w1 {
			t.Errorf("active Pro workspace: %+v", merchants)
		}
		overview, err := adminOverview(ctx, tx, q)
		if err != nil {
			t.Fatal(err)
		}
		if overview.RegisteredUsers != 1 || overview.NewUsers != 1 || overview.TotalWorkspaces != 1 || overview.NewWorkspaces != 1 {
			t.Errorf("active Pro counts: %+v", overview)
		}
	})
	t.Run("historical_revenue_survives_cancellation", func(t *testing.T) {
		historical := q
		historical.From = orderAt.Add(-12 * time.Hour)
		historical.To = historical.From.Add(24 * time.Hour)
		revenue, err := adminRevenue(ctx, tx, historical)
		if err != nil {
			t.Fatal(err)
		}
		if revenue.Transactions != 1 || revenue.PaidCount != 1 || revenue.PaidRevenue.Value == nil || *revenue.PaidRevenue.Value != 2000 || len(revenue.ByPlan) != 1 || len(revenue.ByMerchant) != 1 {
			t.Errorf("historical Pro revenue: %+v", revenue)
		}
		historical.Plan = zeroCode
		revenue, err = adminRevenue(ctx, tx, historical)
		if err != nil {
			t.Fatal(err)
		}
		if revenue.Transactions != 1 || revenue.Pending != 1 || revenue.PaidCount != 0 || revenue.PaidRevenue.Availability != "available" || revenue.PaidRevenue.Value == nil || *revenue.PaidRevenue.Value != 0 {
			t.Errorf("known cancelled plan measured-zero mapping: %+v", revenue)
		}
	})
}

// Regression: a valid plan with only non-paid orders and no subscription must
// still be filterable by plan code. The revenue fact itself owns the plan.
func TestA3PostgresRevenuePlanWithoutSubscription(t *testing.T) {
	_, admin := testPGRepo(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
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
	user, plan, tenant := uuid.NewString(), uuid.NewString(), uuid.NewString()
	planCode := "a3_nosub_" + plan
	orderAt := time.Date(2002, 2, 3, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'fixture',$3)`, user, user+"@invalid.test", orderAt.Add(-time.Hour))
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,billing_period_months) VALUES ($1,$2,'A3 no-sub plan',0,1)`, plan, planCode)
	exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1::uuid,'A3 no-sub workspace',$1::text,$2,$3)`, tenant, user, orderAt.Add(-time.Hour))
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role,joined_at) VALUES ($1,$2,'owner',$3)`, tenant, user, orderAt.Add(-time.Hour))
	for _, status := range []string{"pending", "failed"} {
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,$5,$6,$6)`, tenant, user, plan, uuid.NewString(), status, orderAt)
	}
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		exec("ALTER TABLE public." + table + " FORCE ROW LEVEL SECURITY")
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: orderAt.Add(-time.Hour), To: orderAt.Add(time.Hour), Bucket: "day", Limit: 100, Plan: planCode}
	revenue, err := adminRevenue(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if revenue.Transactions != 2 || revenue.Pending != 1 || revenue.Failed != 1 || revenue.PaidCount != 0 || revenue.PaidRevenue.Availability != "available" || revenue.PaidRevenue.Value == nil || *revenue.PaidRevenue.Value != 0 {
		t.Fatalf("known plan without subscription lost non-paid orders: %+v", revenue)
	}
}
