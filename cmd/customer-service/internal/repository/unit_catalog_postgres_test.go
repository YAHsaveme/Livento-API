package repository

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The three fixed allowances of the plan catalog (migration 000110 + scripts/activate-plan-catalog-v2.sql) and the
// transformation of the unreleased credit schema (000100-000109) on THROWAWAY databases: set LIVENTO_M3_TEST_DATABASE_URL to a
// superuser DSN of a disposable server (the tests create and drop their own databases, never the one in the URL).

type unitPlan struct {
	code                  string
	amount                int64
	minutes, photo, video int
}

// The numbers Anh's team decided on 2026-11-08 (live minutes / photo units / video units per plan). Prices are unchanged.
var unitPlans = []unitPlan{
	{"img10", 50000, 0, 10, 0}, {"img20", 100000, 0, 22, 0}, {"img50", 250000, 0, 55, 0},
	{"vid1", 49000, 0, 0, 1}, {"vid3", 147000, 0, 5, 3}, {"vid5", 245000, 0, 0, 6},
	{"live30", 249000, 30, 10, 0}, {"live55", 419000, 55, 20, 0},
	{"combo-shop", 499000, 55, 20, 2}, {"combo-pro", 999000, 110, 45, 4},
}

const tenCodes = `('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro')`

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../../../" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// scratchDatabase creates an empty database next to the one in LIVENTO_M3_TEST_DATABASE_URL, applies the up migrations whose
// version is <= upTo, and drops it (and the per-database admin roles the migrations create) at the end of the test.
func scratchDatabase(t *testing.T, upTo int) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("LIVENTO_M3_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set LIVENTO_M3_TEST_DATABASE_URL for the unit catalog Postgres suite")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "unit_scratch_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		var suffix string
		_ = admin.QueryRow(ctx, `SELECT left(encode(sha256(convert_to($1,'UTF8')),'hex'),16)`, name).Scan(&suffix)
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		if rows, err := admin.Query(ctx, `SELECT rolname FROM pg_roles WHERE rolname LIKE 'platform_admin\_%' AND rolname LIKE '%\_'||$1`, suffix); err == nil {
			var roles []string
			for rows.Next() {
				var r string
				_ = rows.Scan(&r)
				roles = append(roles, r)
			}
			rows.Close()
			for _, r := range roles {
				_, _ = admin.Exec(ctx, `DROP ROLE IF EXISTS "`+r+`"`)
			}
		}
		_, _ = admin.Exec(ctx, `DROP ROLE IF EXISTS unit_probe`)
		admin.Close()
	})
	files, err := filepath.Glob("../../../../migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations not found: %v", err)
	}
	sort.Strings(files)
	for _, f := range files {
		version, _ := strconv.Atoi(strings.SplitN(filepath.Base(f), "_", 2)[0])
		if version > upTo {
			continue
		}
		sql, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	return pool
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.Fields(sql)[0], err)
	}
}

func seedTenant(t *testing.T, pool *pgxpool.Pool) (tenant, user string) {
	t.Helper()
	tenant, user = uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	mustExec(t, pool, `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, user)
	return tenant, user
}

// Plan seed numbers, wording, closed sale, activation script and drift protection, on a database migrated from EMPTY.
func TestUnitCatalogFromEmptyMigrationsSeedsTheFixedAllowances(t *testing.T) {
	pool := scratchDatabase(t, 1<<30)
	ctx := context.Background()
	for _, want := range unitPlans {
		var amount int64
		var minutes *int
		var photo, video int
		var validity *int64
		var open bool
		err := pool.QueryRow(ctx, `SELECT amount_vnd, live_credit_minutes, photo_units, video_units, credit_validity_seconds, checkout_enabled FROM service_plans WHERE code = $1`, want.code).
			Scan(&amount, &minutes, &photo, &video, &validity, &open)
		if err != nil {
			t.Fatalf("%s: %v", want.code, err)
		}
		gotMinutes := 0
		if minutes != nil {
			gotMinutes = *minutes
		}
		if amount != want.amount || gotMinutes != want.minutes || photo != want.photo || video != want.video || validity == nil || *validity != 30*86400 || open {
			t.Fatalf("%s: amount=%d minutes=%d photo=%d video=%d validity=%v open=%v", want.code, amount, gotMinutes, photo, video, validity, open)
		}
	}
	// TRIAL: 10 live minutes for 7 days, no units, never sold.
	var minutes, photo, video int
	var validity int64
	var open bool
	if err := pool.QueryRow(ctx, `SELECT live_credit_minutes, photo_units, video_units, credit_validity_seconds, checkout_enabled FROM service_plans WHERE code = 'trial'`).
		Scan(&minutes, &photo, &video, &validity, &open); err != nil || minutes != 10 || photo != 0 || video != 0 || validity != 7*86400 || open {
		t.Fatalf("trial: %d %d %d %d %v %v", minutes, photo, video, validity, open, err)
	}
	// No word "credit" anywhere in the seeded plan text.
	var texty int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE (code IN `+tenCodes+` OR code = 'trial')
		AND (name || ' ' || description || ' ' || COALESCE(value_note, '') || ' ' || COALESCE(cta_label, '') || ' ' || benefit_groups::text) ~* 'credit'`).Scan(&texty); err != nil || texty != 0 {
		t.Fatalf("seeded plan text still says credit: %d %v", texty, err)
	}
	// The old columns and tables are gone.
	var leftovers int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM information_schema.columns WHERE column_name IN ('credit_granted', 'amount_credit', 'credit_amount', 'credit_recovered'))
		+ (SELECT count(*) FROM pg_tables WHERE tablename LIKE 'credit\_wallet%')`).Scan(&leftovers); err != nil || leftovers != 0 {
		t.Fatalf("credit-era schema left behind: %d %v", leftovers, err)
	}

	// Activation: one transaction, every pack must match the sheet exactly, and it opens sale of the ten (never trial).
	activate := readRepoFile(t, "scripts/activate-plan-catalog-v2.sql")
	restore := func() {
		for _, p := range unitPlans {
			mustExec(t, pool, `UPDATE service_plans SET amount_vnd = $2, original_amount_vnd = $2, live_credit_minutes = NULLIF($3, 0), photo_units = $4, video_units = $5,
				credit_validity_seconds = 30*86400, billing_period_unit = 'day', billing_period_count = 30, is_active = TRUE, checkout_enabled = FALSE WHERE code = $1`,
				p.code, p.amount, p.minutes, p.photo, p.video)
		}
	}
	openCount := func() (n int) {
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE checkout_enabled AND code IN `+tenCodes).Scan(&n)
		return n
	}
	for name, drift := range map[string]string{
		"photo units":               `UPDATE service_plans SET photo_units = photo_units + 1 WHERE code = 'combo-pro'`,
		"video units":               `UPDATE service_plans SET video_units = video_units + 1 WHERE code = 'vid5'`,
		"a photo plan grows videos": `UPDATE service_plans SET video_units = 1 WHERE code = 'img10'`,
		"minutes":                   `UPDATE service_plans SET live_credit_minutes = 1 WHERE code = 'live55'`,
		"amount":                    `UPDATE service_plans SET amount_vnd = 1000, original_amount_vnd = 1000 WHERE code = 'combo-pro'`,
		"expiry":                    `UPDATE service_plans SET credit_validity_seconds = 86400 WHERE code = 'img10'`,
		"period":                    `UPDATE service_plans SET billing_period_count = 7 WHERE code = 'vid1'`,
		"inactive":                  `UPDATE service_plans SET is_active = FALSE WHERE code = 'img20'`,
	} {
		restore()
		mustExec(t, pool, drift)
		if _, err := pool.Exec(ctx, activate); err == nil || !strings.Contains(err.Error(), "drifted") {
			t.Fatalf("%s: a drifted pack must abort the activation, got %v", name, err)
		}
		if n := openCount(); n != 0 {
			t.Fatalf("%s: a failed activation must enable nothing, %d are on sale", name, n)
		}
	}
	restore()
	mustExec(t, pool, activate)
	mustExec(t, pool, activate) // safe to repeat
	var trialOpen bool
	if openCount() != 10 || pool.QueryRow(ctx, `SELECT checkout_enabled FROM service_plans WHERE code = 'trial'`).Scan(&trialOpen) != nil || trialOpen {
		t.Fatalf("a clean catalog activates the ten and never trial: %d open, trial open=%v", openCount(), trialOpen)
	}
}

// Rolling 000110 back and forward again: refused while any unit data exists, refused for an unprivileged role, restores the
// credit-era schema and catalog when empty, and the next up seeds the allowances again.
func TestUnitMigrationDownGuardsDataAndRoundTrips(t *testing.T) {
	pool := scratchDatabase(t, 1<<30)
	ctx := context.Background()
	down := readRepoFile(t, "migrations/000110_unit_wallet_no_credit.down.sql")
	up := readRepoFile(t, "migrations/000110_unit_wallet_no_credit.up.sql")
	tenant, _ := seedTenant(t, pool)
	mustExec(t, pool, `INSERT INTO unit_wallet_lots (tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, 'video', 'blocker', 1, 1)`, tenant)
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "unit wallet has balances") {
		t.Fatalf("wallet rows must block the rollback: %v", err)
	}
	mustExec(t, pool, `DELETE FROM unit_wallet_lots`)
	mustExec(t, pool, `INSERT INTO unit_wallet_fences (tenant_id, unit_kind, consume_key) VALUES ($1, 'photo', 'blocker')`, tenant)
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "unit wallet has balances") {
		t.Fatalf("a fence must block the rollback: %v", err)
	}
	mustExec(t, pool, `DELETE FROM unit_wallet_fences`)
	mustExec(t, pool, `CREATE ROLE unit_probe NOSUPERUSER NOBYPASSRLS`)
	if err := func() error {
		c, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		if _, err = c.Exec(ctx, `SET ROLE unit_probe`); err != nil {
			return err
		}
		_, err = c.Exec(ctx, down)
		_, _ = c.Exec(ctx, `RESET ROLE`)
		return err
	}(); err == nil || !strings.Contains(err.Error(), "superuser or BYPASSRLS") {
		t.Fatalf("an unprivileged role must be refused: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE service_plans SET photo_units = 1 WHERE code = 'img10'`); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, down)
	var creditWallet, unitWallet, img10Credit, comboCredit int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'credit\_wallet\_%'`).Scan(&creditWallet)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'unit\_wallet\_%'`).Scan(&unitWallet)
	_ = pool.QueryRow(ctx, `SELECT credit_granted FROM service_plans WHERE code = 'img10'`).Scan(&img10Credit)
	_ = pool.QueryRow(ctx, `SELECT credit_granted FROM service_plans WHERE code = 'combo-pro'`).Scan(&comboCredit)
	if creditWallet != 4 || unitWallet != 0 || img10Credit != 50 || comboCredit != 421 {
		t.Fatalf("rollback restores the credit-era schema and the 000101 amounts: credit tables=%d unit tables=%d img10=%d combo-pro=%d", creditWallet, unitWallet, img10Credit, comboCredit)
	}
	mustExec(t, pool, up)
	mustExec(t, pool, up) // re-runnable
	var photo, video int
	if err := pool.QueryRow(ctx, `SELECT photo_units, video_units FROM service_plans WHERE code = 'vid3'`).Scan(&photo, &video); err != nil || photo != 5 || video != 3 {
		t.Fatalf("up seeds the allowances again: %d %d %v", photo, video, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'unit\_wallet\_%'`).Scan(&unitWallet); err != nil || unitWallet != 4 {
		t.Fatalf("unit wallet tables after up: %d %v", unitWallet, err)
	}
}

// From the credit-era schema (000109): empty tables convert in place; any credit data is refused, never converted into units.
func TestUnitMigrationFromTheCreditSchemaRefusesCreditData(t *testing.T) {
	pool := scratchDatabase(t, 109)
	ctx := context.Background()
	up := readRepoFile(t, "migrations/000110_unit_wallet_no_credit.up.sql")
	tenant, user := seedTenant(t, pool)
	var plan string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM service_plans WHERE code = 'img10'`).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, insert, cleanup, want string }{
		{"a credit lot", `INSERT INTO credit_wallet_lots (tenant_id, grant_key, granted, remaining) VALUES ('` + tenant + `', 'k', 5, 5)`, `DELETE FROM credit_wallet_lots`, "holds rows"},
		{"a credit fence", `INSERT INTO credit_wallet_fences (tenant_id, consume_key) VALUES ('` + tenant + `', 'k')`, `DELETE FROM credit_wallet_fences`, "holds rows"},
		{"an order that owes credit", `INSERT INTO payment_orders (tenant_id, user_id, plan_id, provider, provider_order_id, idempotency_key, amount_vnd, currency, status, expires_at, credit_granted, grant_key, grant_reason)
			VALUES ('` + tenant + `', '` + user + `', '` + plan + `', 'payos', 'po-1', 'idem-1', 50000, 'VND', 'pending', now() + interval '1 hour', 50, 'order:1', 'plan purchase')`,
			`DELETE FROM payment_orders`, "credit obligation"},
		{"a credit-charged media order", `INSERT INTO media_orders (id, tenant_id, created_by, order_type, quantity, credit_amount, form, idempotency_key, request_hash, consume_key)
			VALUES (gen_random_uuid(), '` + tenant + `', '` + user + `', 'photo', 2, 10, '{}', 'idem-key-1', 'h', 'media-order:x:1')`, `DELETE FROM media_orders`, "media orders charged in credit"},
		{"a credit-era charge attempt", `INSERT INTO media_order_intents (order_id, attempt, tenant_id, idempotency_key, request_hash, actor, amount, consume_key)
			VALUES (gen_random_uuid(), 1, '` + tenant + `', 'idem-key-1', 'h', 'x', 10, 'media-order:x:1')`, `DELETE FROM media_order_intents`, "charge attempts of the credit era"},
	}
	for _, c := range cases {
		mustExec(t, pool, c.insert)
		if _, err := pool.Exec(ctx, up); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s must stop the migration (%q): %v", c.name, c.want, err)
		}
		mustExec(t, pool, c.cleanup)
	}
	// nothing was changed by the refusals; with no data the migration converts in place
	var stillCredit int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'credit\_wallet\_%'`).Scan(&stillCredit); err != nil || stillCredit != 4 {
		t.Fatalf("a refused migration leaves the credit schema untouched: %d %v", stillCredit, err)
	}
	mustExec(t, pool, up)
	var photo, video int
	if err := pool.QueryRow(ctx, `SELECT photo_units, video_units FROM service_plans WHERE code = 'combo-shop'`).Scan(&photo, &video); err != nil || photo != 20 || video != 2 {
		t.Fatalf("combo-shop = 20 photo + 2 video: %d %d %v", photo, video, err)
	}
	// the two kinds are separate in the converted schema: one key may exist once per kind, and a kind is mandatory
	mustExec(t, pool, `INSERT INTO unit_wallet_lots (tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, 'photo', 'order:1', 20, 20)`, tenant)
	mustExec(t, pool, `INSERT INTO unit_wallet_lots (tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, 'video', 'order:1', 2, 2)`, tenant)
	if _, err := pool.Exec(ctx, `INSERT INTO unit_wallet_lots (tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, 'photo', 'order:1', 1, 1)`, tenant); err == nil {
		t.Fatal("the same key twice in one kind must be refused")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO unit_wallet_lots (tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, 'credit', 'x', 1, 1)`, tenant); err == nil {
		t.Fatal("an unknown kind must be refused")
	}
}

// A refund finished under the credit schema (minutes only, zero credit) and a pending one survive 000110 up and back down: the
// completed row gets zero recovery of both unit kinds, the pending row keeps NULL, and the rollback maps zero units back to
// credit_recovered = 0 before the old completed-row rule is validated.
func TestUnitMigrationKeepsCompletedAndPendingRefundsAcrossUpAndDown(t *testing.T) {
	pool := scratchDatabase(t, 109)
	ctx := context.Background()
	up := readRepoFile(t, "migrations/000110_unit_wallet_no_credit.up.sql")
	down := readRepoFile(t, "migrations/000110_unit_wallet_no_credit.down.sql")
	tenant, user := seedTenant(t, pool)
	var plan string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM service_plans WHERE code = 'live30'`).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	order := func(n string) string {
		id := uuid.NewString()
		mustExec(t, pool, `INSERT INTO payment_orders (id, tenant_id, user_id, plan_id, provider, provider_order_id, idempotency_key, amount_vnd, currency, status, expires_at, credit_grant_ms, grant_key, grant_reason)
			VALUES ($1::uuid, $2, $3, $4, 'payos', $5, $5, 249000, 'VND', 'paid', now() + interval '1 hour', 1800000, 'order:'||$1::text, 'plan purchase')`, id, tenant, user, plan, "po-"+n)
		return id
	}
	done, pending := order("done"), order("pending")
	mustExec(t, pool, `INSERT INTO payment_order_refunds (order_id, tenant_id, amount_vnd, reason, operator, state, minutes_granted_ms, minutes_recovered_ms, credit_granted, credit_recovered, completed_at)
		VALUES ($1, $2, 249000, 'r', 'op', 'refunded', 1800000, 600000, 0, 0, now())`, done, tenant)
	mustExec(t, pool, `INSERT INTO payment_order_refunds (order_id, tenant_id, amount_vnd, reason, operator, state, minutes_granted_ms, credit_granted)
		VALUES ($1, $2, 249000, 'r', 'op', 'pending', 1800000, 0)`, pending, tenant)
	check := func(step, doneCols, pendCols string) {
		t.Helper()
		var d, p string
		if err := pool.QueryRow(ctx, `SELECT `+doneCols+` FROM payment_order_refunds WHERE order_id = $1`, done).Scan(&d); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT `+pendCols+` FROM payment_order_refunds WHERE order_id = $1`, pending).Scan(&p); err != nil {
			t.Fatal(err)
		}
		if (d != "0|0" && d != "0") || p != "null" {
			t.Fatalf("%s: completed=%q pending=%q", step, d, p)
		}
	}
	unitCols := `photo_units_recovered || '|' || video_units_recovered`
	unitPending := `coalesce(photo_units_recovered::text, 'null')`
	mustExec(t, pool, up)
	check("up", unitCols, unitPending)
	mustExec(t, pool, down)
	check("down", `credit_recovered::text`, `coalesce(credit_recovered::text, 'null')`)
	mustExec(t, pool, up)
	check("up again", unitCols, unitPending)
	// the immutability guard is back in force: a finished refund cannot change
	if _, err := pool.Exec(ctx, `UPDATE payment_order_refunds SET photo_units_recovered = 0 WHERE order_id = $1`, done); err == nil {
		t.Fatal("a finished refund must stay immutable after the migration")
	}
}
