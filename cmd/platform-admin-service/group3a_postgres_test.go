package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Real-Postgres suite for Group 3A (plans, wallet commands, ledger shape, audit routes). Same environment as the M4 suite:
// LIVENTO_M4_TEST_DATABASE_URL is a SUPERUSER URL of a local disposable database migrated with the whole chain. The suite
// creates its own restricted login role for plan management to exercise the production privilege model.

type g3aEnv struct {
	t      *testing.T
	admin  *pgxpool.Pool
	repo   *pgRepository
	tenant string
	login  string
}

func newG3AEnv(t *testing.T) *g3aEnv {
	t.Helper()
	raw := m4TestURL(t)
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	e := &g3aEnv{t: t, admin: admin, tenant: uuid.NewString()}
	user := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, user)
	var group string
	if err := admin.QueryRow(ctx, `SELECT 'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group); err != nil {
		t.Fatal(err)
	}
	e.login = "g3a_plans_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	e.exec(`CREATE ROLE ` + e.login + ` LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'g3apw'`)
	e.exec(`GRANT ` + group + ` TO ` + e.login)
	u, _ := url.Parse(raw)
	u.User = url.UserPassword(e.login, "g3apw")
	plans, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	e.repo = &pgRepository{plans: plans, commands: admin}
	t.Cleanup(func() {
		plans.Close()
		_, _ = admin.Exec(ctx, `DROP OWNED BY `+e.login)
		_, _ = admin.Exec(ctx, `DROP ROLE IF EXISTS `+e.login)
	})
	return e
}

func (e *g3aEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *g3aEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestPlansRoleIsRestrictedAndPlanLifecycleWorksOnPostgres(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	if err := validatePlansRole(ctx, e.repo.plans); err != nil {
		t.Fatalf("the migration's grants satisfy the role validator: %v", err)
	}
	// the role holds column grants only: no code change, no delete, no truncate, no other table
	for _, sql := range []string{`UPDATE service_plans SET code = 'hijack' WHERE code = 'free'`, `DELETE FROM service_plans WHERE code = 'free'`,
		`UPDATE service_plans SET entitlements = '{}'::jsonb WHERE code = 'free'`, `UPDATE service_plans SET product_kind = 'topup' WHERE code = 'free'`,
		`SELECT 1 FROM users LIMIT 1`, `UPDATE service_plan_history SET operator = 'x'`} {
		if _, err := e.repo.plans.Exec(ctx, sql); err == nil {
			t.Fatalf("the plans role must not run: %s", sql)
		}
	}
	code := "g3a-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	secs := int64(7 * 86400)
	plan := planView{Code: code, Name: "G3A plan", AmountVND: 99000, OriginalAmountVND: 120000, ProductKind: "plan", BillingPeriodUnit: "day", BillingPeriodCount: 7, ValidityDays: 7,
		LiveMinutes: 20, PhotoUnits: 10, ValiditySeconds: &secs, BenefitGroups: []benefitGroup{{Title: "Gồm", Items: []string{"20 phút"}}}, CTALabel: "Mua gói", SortOrder: 500}
	created, err := e.repo.CreatePlan(ctx, plan, "live30", "operator-1")
	if err != nil || created.IsActive || created.CheckoutEnabled || created.LiveMinutes != 20 || created.EligibilityRank == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	var ent string
	if err := e.admin.QueryRow(ctx, `SELECT (entitlements = (SELECT entitlements FROM service_plans WHERE code = 'live30'))::text FROM service_plans WHERE code = $1`, code).Scan(&ent); err != nil || ent != "true" {
		t.Fatalf("entitlements copied: %s %v", ent, err)
	}
	if _, err := e.repo.CreatePlan(ctx, plan, "", "operator-1"); !errors.Is(err, errPlanExists) {
		t.Fatalf("duplicate code: %v", err)
	}
	if _, err := e.repo.CreatePlan(ctx, planView{Code: code + "x", Name: "x", BillingPeriodUnit: "day", BillingPeriodCount: 7, ProductKind: "plan", BenefitGroups: []benefitGroup{}}, "no-such-plan", "operator-1"); !errors.Is(err, errCopySource) {
		t.Fatalf("copy source: %v", err)
	}
	open := true
	patch := planPatchInput{CheckoutEnabled: &open, IsActive: &open}
	updated, err := e.repo.UpdatePlan(ctx, code, created.UpdatedAt, "operator-2", func(cur planView) (planView, error) { return applyPatch(cur, patch) })
	if err != nil || !updated.IsActive || !updated.CheckoutEnabled || !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("open the sale: %+v %v", updated, err)
	}
	var conflict planConflict
	if _, err := e.repo.UpdatePlan(ctx, code, created.UpdatedAt, "operator-2", func(cur planView) (planView, error) { return cur, nil }); !errors.As(err, &conflict) || !conflict.current.CheckoutEnabled {
		t.Fatalf("a stale version conflicts and returns the current plan: %v", err)
	}
	price, days := int64(149000), 14
	updated, err = e.repo.UpdatePlan(ctx, code, updated.UpdatedAt, "operator-2", func(cur planView) (planView, error) {
		return applyPatch(cur, planPatchInput{AmountVND: &price, ValidityDays: &days})
	})
	if err != nil || updated.AmountVND != 149000 || updated.OriginalAmountVND != 149000 || updated.ValidityDays != 14 || *updated.ValiditySeconds != 14*86400 {
		t.Fatalf("price and validity: %+v %v", updated, err)
	}
	// a database rule the application missed is a PLAN_INVALID, not a 500
	if _, err := e.repo.UpdatePlan(ctx, code, updated.UpdatedAt, "operator-2", func(cur planView) (planView, error) {
		cur.OriginalAmountVND = cur.AmountVND - 1
		return cur, nil
	}); !isPlanInvalid(err) {
		t.Fatalf("original price below the charged price: %v", err)
	}
	if _, err := e.repo.UpdatePlan(ctx, "no-such-plan", time.Now(), "operator-2", func(cur planView) (planView, error) { return cur, nil }); !errors.Is(err, errPlanNotFound) {
		t.Fatalf("missing plan: %v", err)
	}
	// the protected plan
	free := e.listPlan(t, "free")
	off := false
	if _, err := e.repo.UpdatePlan(ctx, "free", free.UpdatedAt, "operator-2", func(cur planView) (planView, error) { return applyPatch(cur, planPatchInput{IsActive: &off}) }); !isPlanInvalid(err) {
		t.Fatalf("free cannot be deactivated: %v", err)
	}
	// the history holds both sides of every successful change, in order, and cannot be edited
	if n := e.count(`SELECT count(*) FROM service_plan_history WHERE plan_code = $1`, code); n != 3 {
		t.Fatalf("history rows: %d", n)
	}
	var beforeAmt, afterAmt int64
	if err := e.admin.QueryRow(context.Background(), `SELECT (before->>'amount_vnd')::bigint, (after->>'amount_vnd')::bigint FROM service_plan_history WHERE plan_code = $1 ORDER BY id DESC LIMIT 1`, code).Scan(&beforeAmt, &afterAmt); err != nil || beforeAmt != 99000 || afterAmt != 149000 {
		t.Fatalf("before/after: %d %d %v", beforeAmt, afterAmt, err)
	}
	if _, err := e.admin.Exec(ctx, `DELETE FROM service_plan_history WHERE plan_code = $1`, code); err == nil {
		t.Fatal("history is append-only even for a superuser")
	}
	list, err := e.repo.ListPlans(ctx)
	if err != nil || len(list) < 3 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	e.exec(`ALTER TABLE service_plan_history DISABLE TRIGGER USER`)
	e.exec(`DELETE FROM service_plan_history WHERE plan_code = $1`, code)
	e.exec(`ALTER TABLE service_plan_history ENABLE TRIGGER USER`)
	e.exec(`DELETE FROM service_plans WHERE code = $1`, code)
}

func (e *g3aEnv) listPlan(t *testing.T, code string) planView {
	t.Helper()
	list, err := e.repo.ListPlans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Code == code {
			return p
		}
	}
	t.Fatalf("plan %s not found", code)
	return planView{}
}

func TestWalletCommandsOnPostgresAreKeyedImmutableAndTrialAware(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	key := uuid.NewString()
	sp := walletCommandSpec{ID: key, TenantID: e.tenant, Wallet: walletPhoto, Action: actionGrant, AmountUnits: 40, Reason: "goodwill", Operator: "op-1", Ref: "order-77"}
	cmd, created, err := e.repo.CreateWalletCommand(ctx, sp)
	if err != nil || !created || cmd.ID != key || cmd.GrantKey != "admin:"+key || cmd.Wallet != walletPhoto || cmd.AmountUnits == nil || *cmd.AmountUnits != 40 || cmd.AmountMS != 0 || cmd.Ref == nil || *cmd.Ref != "order-77" {
		t.Fatalf("create: %+v %v %v", cmd, created, err)
	}
	if again, created, err := e.repo.CreateWalletCommand(ctx, sp); err != nil || created || again.ID != key {
		t.Fatalf("same key, same payload: %+v %v %v", again, created, err)
	}
	other := sp
	other.AmountUnits = 41
	if _, _, err := e.repo.CreateWalletCommand(ctx, other); !errors.Is(err, errIdempotencyReused) {
		t.Fatalf("same key, other payload: %v", err)
	}
	// one unresolved command per tenant, whatever its kind
	second := walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionDeduct, AmountMS: 60000, Reason: "undo grant", Operator: "op-2"}
	if open, created, err := e.repo.CreateWalletCommand(ctx, second); err != nil || created || open.ID != key {
		t.Fatalf("the open command is returned: %+v %v %v", open, created, err)
	}
	if _, _, err := e.repo.CreateWalletCommand(ctx, walletCommandSpec{TenantID: uuid.NewString(), Wallet: walletMinutes, Action: actionGrant, AmountMS: 60000, Reason: "ghost tenant", Operator: "op"}); !errors.Is(err, errTenantNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
	// the payload is immutable, and the shape rules hold for any writer
	for _, sql := range []string{`UPDATE platform_admin_credit_commands SET amount_units = 1 WHERE id = $1::uuid`, `UPDATE platform_admin_credit_commands SET wallet = 'minutes' WHERE id = $1::uuid`,
		`UPDATE platform_admin_credit_commands SET ref = 'x' WHERE id = $1::uuid`, `UPDATE platform_admin_credit_commands SET trial = true WHERE id = $1::uuid`} {
		if _, err := e.admin.Exec(ctx, sql, key); err == nil {
			t.Fatalf("immutable payload: %s", sql)
		}
	}
	for _, sql := range []string{
		`INSERT INTO platform_admin_credit_commands (tenant_id, amount_ms, reason, grant_key, created_by, wallet, amount_units) VALUES ($1::uuid, 60000, 'bad shape', 'admin:x', 'op', 'credit', 5)`,
		`INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by, wallet, action) VALUES (gen_random_uuid(), $1::uuid, 60000, 'bad shape', 'admin:x', 'op', 'minutes', 'refund')`,
		`INSERT INTO platform_admin_credit_commands (tenant_id, amount_ms, reason, grant_key, created_by, trial, wallet, action, amount_units) VALUES ($1::uuid, 0, 'bad trial', 'admin:x', 'op', true, 'credit', 'grant', 5)`,
	} {
		if _, err := e.admin.Exec(ctx, sql, e.tenant); err == nil {
			t.Fatalf("shape rule: %s", sql)
		}
	}
	// resolve it, then a trial: prior trials are found only once they granted (or may have)
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'dispatching' WHERE id = $1::uuid`, key)
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'granted' WHERE id = $1::uuid`, key)
	days := int64(7 * 86400)
	trial := walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "first trial", Operator: "op-1", Trial: true, ValiditySeconds: &days}
	if prior, err := e.repo.PriorTrialGrants(ctx, e.tenant, ""); err != nil || len(prior) != 0 {
		t.Fatalf("no trial yet: %v %v", prior, err)
	}
	tc, created, err := e.repo.CreateWalletCommand(ctx, trial)
	if err != nil || !created || !tc.Trial || tc.ValiditySeconds == nil || *tc.ValiditySeconds != 604800 {
		t.Fatalf("trial: %+v %v %v", tc, created, err)
	}
	if prior, _ := e.repo.PriorTrialGrants(ctx, e.tenant, ""); len(prior) != 1 {
		t.Fatalf("a draft trial counts: it dispatches later without the tenant lock: %v", prior)
	}
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'dispatching' WHERE id = $1::uuid`, tc.ID)
	prior, err := e.repo.PriorTrialGrants(ctx, e.tenant, "")
	if err != nil || len(prior) != 1 || prior[0].ID != tc.ID {
		t.Fatalf("a dispatching trial may have granted: %v %v", prior, err)
	}
	if prior, _ := e.repo.PriorTrialGrants(ctx, e.tenant, tc.ID); len(prior) != 0 {
		t.Fatal("an idempotent retry excludes itself")
	}
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, tc.ID)
	if prior, _ := e.repo.PriorTrialGrants(ctx, e.tenant, ""); len(prior) != 0 {
		t.Fatalf("a rejected trial granted nothing: %v", prior)
	}
}

func TestMigrationsKeepTheAuditRoutesAndAllowAnOperatorDeductionInTheLedger(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	// Earlier suites replay older migrations (and so older route lists): re-apply, in order, every migration that rewrites the list,
	// which is what the end of the chain does. A later migration that drops a route of this service fails the check below.
	files, _ := filepath.Glob("../../migrations/*.up.sql")
	sort.Strings(files)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(f) >= "000092_" && strings.Contains(string(raw), "platform_admin_audit_route_check") {
			// 000110 reshaped what 000102 (plans role grants: credit_granted) and 000104 (credit_wallet_lots, the 'credit' receipt wallet)
			// still name: replay them with the names of today.
			replay := strings.NewReplacer("credit_granted, ", "photo_units, video_units, ", "credit_wallet_lots", "unit_wallet_lots",
				"wallet IN ('minutes', 'credit')", "wallet IN ('minutes', 'photo', 'video')").Replace(string(raw))
			e.exec(replay)
		}
	}
	var def string
	if err := e.admin.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'platform_admin_audit_route_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	// Every route this service writes must be in the CHECK at the END of the chain: a later migration that rewrites the list
	// without them would turn their audit into a 503 (fail closed).
	for _, route := range []string{plansRoute, planCommandsRoute, tenantWalletsRoute, creditCommandsRoute, creditSummaryRoute, avatarsRoute, avatarCommandsRoute, liveSessionsRoute, sessionCmdRoute, ttsEndpointRoute, ttsCommandRoute, passwordRoute, "authoring-settings", "revenue-orders", "costs-sessions", "customer-detail", "support-command"} {
		if !strings.Contains(def, "'"+route+"'") {
			t.Errorf("audit route %q is missing from platform_admin_audit_route_check", route)
		}
	}
	// the live minute ledger: an operator deduction (adjustment debit, no session) is allowed, nothing looser
	ins := `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key) VALUES ($1, 'adjustment', $2, $3, 'fix', 'op', $4)`
	if _, err := e.admin.Exec(ctx, ins, e.tenant, "debit", 60000, "deduct:admin:"+uuid.NewString()); err != nil {
		t.Fatalf("operator deduction: %v", err)
	}
	for _, tc := range []struct {
		dir string
		ms  int64
	}{{"debit", 0}, {"credit", 60000}} {
		if _, err := e.admin.Exec(ctx, ins, e.tenant, tc.dir, tc.ms, "deduct:admin:"+uuid.NewString()); err == nil {
			t.Fatalf("a session-less adjustment must be a positive debit: %+v", tc)
		}
	}
	if _, err := e.admin.Exec(ctx, `INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key) VALUES ($1, 'usage', 'debit', 5, 'x', 'op', $2)`, e.tenant, uuid.NewString()); err == nil {
		t.Fatal("usage still needs a session")
	}
	e.exec(`ALTER TABLE live_credit_ledger_entries DISABLE TRIGGER USER`)
	e.exec(`DELETE FROM live_credit_ledger_entries WHERE tenant_id = $1`, e.tenant)
	e.exec(`ALTER TABLE live_credit_ledger_entries ENABLE TRIGGER USER`)
}

// Review fix: the duplicate-trial check and the insert are serialized per tenant.
func TestConcurrentTrialRequestsOfOneTenantCreateExactlyOneCommand(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	days := int64(7 * 86400)
	const n = 12
	type result struct {
		created bool
		dup     bool
		err     error
	}
	results := make(chan result, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			sp := walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "race trial", Operator: "op", Trial: true, ValiditySeconds: &days}
			_, created, err := e.repo.CreateWalletCommand(ctx, sp)
			var dup *trialDuplicateError
			results <- result{created, errors.As(err, &dup), err}
		}()
	}
	close(start)
	made := 0
	for i := 0; i < n; i++ {
		r := <-results
		if r.err != nil && !r.dup {
			t.Fatal(r.err)
		}
		if r.created {
			made++
		}
	}
	if made != 1 || e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE tenant_id = $1 AND trial`, e.tenant) != 1 {
		t.Fatalf("exactly one trial command may be created, got %d", made)
	}
	// once that trial has (maybe) granted, a new one is a warning, and a confirmed one goes through
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'dispatching' WHERE tenant_id = $1`, e.tenant)
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'granted' WHERE tenant_id = $1`, e.tenant)
	sp := walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "second trial", Operator: "op", Trial: true, ValiditySeconds: &days}
	var dup *trialDuplicateError
	if _, _, err := e.repo.CreateWalletCommand(ctx, sp); !errors.As(err, &dup) || len(dup.prior) != 1 {
		t.Fatalf("warning: %v", err)
	}
	sp.DupConfirmed = true
	if c, created, err := e.repo.CreateWalletCommand(ctx, sp); err != nil || !created || !c.DuplicateTrialConfirmed {
		t.Fatalf("confirmed: %+v %v %v", c, created, err)
	}
}

// Review fix: migration 000103 is repeatable, also with rows present (a trial and a credit command).
func TestMigration103RerunsAndDownUpKeepTheRowsWithTheirShape(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	days := int64(7 * 86400)
	if _, _, err := e.repo.CreateWalletCommand(ctx, walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "trial rows", Operator: "op", Trial: true, ValiditySeconds: &days}); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'dispatching' WHERE tenant_id = $1`, e.tenant)
	e.exec(`UPDATE platform_admin_credit_commands SET status = 'granted' WHERE tenant_id = $1`, e.tenant)
	if _, _, err := e.repo.CreateWalletCommand(ctx, walletCommandSpec{TenantID: e.tenant, Wallet: walletPhoto, Action: actionGrant, AmountUnits: 5, Reason: "credit row", Operator: "op"}); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		raw, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	up110, down110 := read("000110_unit_wallet_no_credit.up.sql"), read("000110_unit_wallet_no_credit.down.sql")
	shape := func(step string) {
		if n := e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE tenant_id = $1 AND ((trial AND wallet = 'minutes') OR (wallet = 'photo' AND amount_units = 5))`, e.tenant); n != 2 {
			t.Fatalf("after %s the trial and the unit command keep their shape: %d", step, n)
		}
	}
	// The wallet command table was shaped by 000103 and reshaped by 000110: a rerun of 000110 with rows present keeps every row, and its
	// rollback REFUSES while a unit command exists (the evidence is never destroyed); the trial row alone would not block it.
	for _, step := range []string{"rerun", "rerun again"} {
		if _, err := e.admin.Exec(ctx, up110); err != nil {
			t.Fatalf("%s with rows present: %v", step, err)
		}
		shape(step)
	}
	if _, err := e.admin.Exec(ctx, down110); err == nil || !strings.Contains(err.Error(), "admin unit commands exist") {
		t.Fatalf("a unit command must block the rollback: %v", err)
	}
	shape("the refused rollback")
}

// Review fixes: opening a plan needs the entitlement keys of sellable plans; a plan in use keeps its tier and price floor.
func TestPlanEntitlementsAndInUseLocksOnPostgres(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	code := "g3b-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	secs := int64(30 * 86400)
	bare := planView{Code: code, Name: "Bare", AmountVND: 99000, OriginalAmountVND: 99000, ProductKind: "plan", BillingPeriodUnit: "day", BillingPeriodCount: 30, ValidityDays: 30,
		LiveMinutes: 10, ValiditySeconds: &secs, BenefitGroups: []benefitGroup{}, SortOrder: 600}
	created, err := e.repo.CreatePlan(ctx, bare, "", "op")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.exec(`DELETE FROM customer_subscriptions WHERE plan_code_snapshot = $1`, code)
		e.exec(`ALTER TABLE service_plan_history DISABLE TRIGGER USER`)
		e.exec(`DELETE FROM service_plan_history WHERE plan_code = $1`, code)
		e.exec(`ALTER TABLE service_plan_history ENABLE TRIGGER USER`)
		e.exec(`DELETE FROM service_plans WHERE code = $1`, code)
	})
	on := true
	open := func(cur planView) (planView, error) {
		return applyPatch(cur, planPatchInput{IsActive: &on, CheckoutEnabled: &on})
	}
	if _, err := e.repo.UpdatePlan(ctx, code, created.UpdatedAt, "op", open); !errors.As(err, new(planEntitlementsRequired)) {
		t.Fatalf("a plan without entitlements cannot open: %v", err)
	}
	// give it the keys of `month` (what copy_entitlements_from does), then it opens
	e.exec(`UPDATE service_plans SET entitlements = (SELECT entitlements FROM service_plans WHERE code = 'month') WHERE code = $1`, code)
	cur := e.listPlan(t, code)
	opened, err := e.repo.UpdatePlan(ctx, code, cur.UpdatedAt, "op", open)
	if err != nil || !opened.IsActive || !opened.CheckoutEnabled {
		t.Fatalf("opens with the keys: %+v %v", opened, err)
	}
	// unreferenced: tier and price may change
	rank, lowerRank := 7, 3
	upd, err := e.repo.UpdatePlan(ctx, code, opened.UpdatedAt, "op", func(c planView) (planView, error) {
		return applyPatch(c, planPatchInput{EligibilityRank: &rank})
	})
	if err != nil || upd.EligibilityRank == nil || *upd.EligibilityRank != 7 {
		t.Fatalf("unreferenced plan: %+v %v", upd, err)
	}
	opened = upd
	// bind a subscription: now the tier and the price floor are locked
	e.exec(`INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, plan_code_snapshot) SELECT $1::uuid, id, 'active', 'test', code FROM service_plans WHERE code = $2::text`, e.tenant, code)
	zero := int64(0)
	off := false
	for field, patch := range map[string]planPatchInput{"eligibility_rank": {EligibilityRank: &lowerRank}, "amount_vnd": {AmountVND: &zero, CheckoutEnabled: &off}} {
		var locked planLocked
		_, err := e.repo.UpdatePlan(ctx, code, opened.UpdatedAt, "op", func(c planView) (planView, error) { return applyPatch(c, patch) })
		if !errors.As(err, &locked) || locked.field != field {
			t.Fatalf("%s must be locked: %v", field, err)
		}
	}
	name := "Renamed while in use"
	if upd, err := e.repo.UpdatePlan(ctx, code, opened.UpdatedAt, "op", func(c planView) (planView, error) { return applyPatch(c, planPatchInput{Name: &name}) }); err != nil || upd.Name != name {
		t.Fatalf("other fields stay editable: %+v %v", upd, err)
	}
}

// Round 2: a trial in ANY live state (draft included) blocks another one, so A's later dispatch cannot race B's insert.
func TestATrialDraftBlocksAnotherTrialThroughItsWholeLifecycle(t *testing.T) {
	e := newG3AEnv(t)
	ctx := context.Background()
	days := int64(7 * 86400)
	trial := func() walletCommandSpec {
		return walletCommandSpec{TenantID: e.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "interleaved trial", Operator: "op", Trial: true, ValiditySeconds: &days}
	}
	a, created, err := e.repo.CreateWalletCommand(ctx, trial())
	if err != nil || !created {
		t.Fatalf("A: %+v %v %v", a, created, err)
	}
	var dup *trialDuplicateError
	if _, _, err := e.repo.CreateWalletCommand(ctx, trial()); !errors.As(err, &dup) {
		t.Fatalf("B while A is a draft must be refused: %v", err)
	}
	if _, err := e.repo.BeginDispatch(ctx, a.ID, "op"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.repo.CreateWalletCommand(ctx, trial()); !errors.As(err, &dup) {
		t.Fatalf("B while A is dispatching must be refused: %v", err)
	}
	if err := e.repo.FinishCreditCommand(ctx, a.ID, "op", cmdGranted, "granted", 200, ""); err != nil {
		t.Fatal(err)
	}
	// A left the open-command index (it is resolved): only the trial check stands between B and a second trial
	if _, _, err := e.repo.CreateWalletCommand(ctx, trial()); !errors.As(err, &dup) || len(dup.prior) != 1 || dup.prior[0].ID != a.ID {
		t.Fatalf("B after A granted must be refused without confirmation: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE tenant_id = $1 AND trial`, e.tenant); n != 1 {
		t.Fatalf("only A exists: %d", n)
	}
	// a rejected trial granted nothing and does not block
	e2 := newG3AEnv(t)
	r, _, err := e2.repo.CreateWalletCommand(ctx, walletCommandSpec{TenantID: e2.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "rejected trial", Operator: "op", Trial: true, ValiditySeconds: &days})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e2.repo.BeginDispatch(ctx, r.ID, "op"); err != nil {
		t.Fatal(err)
	}
	if err := e2.repo.FinishCreditCommand(ctx, r.ID, "op", cmdRejected, "rejected", 400, ""); err != nil {
		t.Fatal(err)
	}
	if _, created, err := e2.repo.CreateWalletCommand(ctx, walletCommandSpec{TenantID: e2.tenant, Wallet: walletMinutes, Action: actionGrant, AmountMS: 600000, Reason: "after rejection", Operator: "op", Trial: true, ValiditySeconds: &days}); err != nil || !created {
		t.Fatalf("after a rejected trial: %v %v", created, err)
	}
}

// Round 2: a legacy trial DRAFT from before migration 000103 is tagged as a trial by the first run, counts once dispatched, and a
// rerun of the migration is a no-op (the guard would refuse a second tagging).
func TestMigration103TagsALegacyTrialDraftAndARerunTouchesNothing(t *testing.T) {
	root := newG3AEnv(t)
	ctx := context.Background()
	raw := m4TestURL(t)
	const dbName = "livento_g3a_pre103"
	_, _ = root.admin.Exec(ctx, `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)
	root.exec(`CREATE DATABASE ` + dbName)
	u, _ := url.Parse(raw)
	u.Path = "/" + dbName
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = root.admin.Exec(ctx, `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)
	})
	files, _ := filepath.Glob("../../migrations/*.up.sql")
	sort.Strings(files)
	var m103 string
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(filepath.Base(f), "000103_") {
			m103 = string(body)
			break
		}
		if strings.HasPrefix(filepath.Base(f), "000102_") {
			continue // the plans migration is independent of the commands table
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	user, tenant, id := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, sql := range []string{
		`INSERT INTO users (id, email, password_hash) VALUES ('` + user + `', '` + user + `@example.test', 'x')`,
		`INSERT INTO tenants (id, name, slug, created_by) VALUES ('` + tenant + `', 'T', 't-` + tenant + `', '` + user + `')`,
		`INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by, validity_seconds) VALUES ('` + id + `', '` + tenant + `', 600000, 'legacy trial', 'admin:` + id + `', 'op', 1209600)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if _, err := pool.Exec(ctx, m103); err != nil {
		t.Fatalf("migration 103 over a legacy draft trial: %v", err)
	}
	var tagged bool
	if err := pool.QueryRow(ctx, `SELECT trial FROM platform_admin_credit_commands WHERE id = $1::uuid`, id).Scan(&tagged); err != nil || !tagged {
		t.Fatalf("the legacy DRAFT trial is tagged: %v %v", tagged, err)
	}
	// the rest of the chain up to the unit reshape (the repository below reads amount_units)
	var m110 string
	for _, f := range files {
		base := filepath.Base(f)
		if base <= "000103_" || strings.HasPrefix(base, "000111_") || base > "000110_z" {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		if strings.HasPrefix(base, "000110_") {
			m110 = string(body)
		}
	}
	repo := &pgRepository{commands: pool}
	if _, err := repo.BeginDispatch(ctx, id, "op"); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishCreditCommand(ctx, id, "op", cmdGranted, "granted", 200, ""); err != nil {
		t.Fatal(err)
	}
	if prior, err := repo.PriorTrialGrants(ctx, tenant, ""); err != nil || len(prior) != 1 {
		t.Fatalf("detected as a trial after its dispatch: %v %v", prior, err)
	}
	if _, err := pool.Exec(ctx, m110); err != nil {
		t.Fatalf("a rerun must be a no-op, not a guard violation: %v", err)
	}
}
