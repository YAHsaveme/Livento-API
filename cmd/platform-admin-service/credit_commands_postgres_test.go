package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Real-Postgres suite for the credit command store. Set LIVENTO_M4_TEST_DATABASE_URL to a
// SUPERUSER URL of a database migrated with the full chain (the suite creates its own restricted
// login role to exercise the production privilege model).

type m4Env struct {
	t      *testing.T
	admin  *pgxpool.Pool
	repo   *pgRepository
	tenant string
}

// m4TestURL returns the target database URL and refuses anything but a local disposable database: the
// suite runs superuser DDL, creates cluster roles with a fixed password and GRANTs/REVOKEs on tables.
func m4TestURL(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("LIVENTO_M4_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_M4_TEST_DATABASE_URL for the M4 credit command Postgres suite")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Hostname()
	db := strings.TrimPrefix(u.Path, "/")
	if (host != "127.0.0.1" && host != "localhost" && host != "::1") || (db != "livento_028_verify" && db != "livento_m4_test") {
		t.Fatalf("refusing to run the M4 suite against %s/%s: only a local disposable database (livento_028_verify or livento_m4_test) is allowed", host, db)
	}
	return raw
}

func newM4Env(t *testing.T) *m4Env {
	t.Helper()
	raw := m4TestURL(t)
	admin, err := pgxpool.New(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	e := &m4Env{t: t, admin: admin, repo: &pgRepository{commands: admin}, tenant: uuid.NewString()}
	user := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, user)
	return e
}

func (e *m4Env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *m4Env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestOnlyOneUnresolvedCommandExistsPerTenantEvenWhenCreatedConcurrently(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	var created atomic.Int64
	ids := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, isNew, err := e.repo.CreateCreditCommand(ctx, e.tenant, int64(i+1)*60_000, "concurrent create", operatorSubject)
			if err != nil {
				t.Error(err)
				return
			}
			if isNew {
				created.Add(1)
			}
			ids <- c.ID
		}(i)
	}
	wg.Wait()
	close(ids)
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatalf("every caller gets the SAME command (same grant key): %s vs %s", id, first)
		}
	}
	if created.Load() != 1 || e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE tenant_id = $1`, e.tenant) != 1 ||
		e.count(`SELECT count(*) FROM platform_admin_credit_command_events WHERE command_id = $1::uuid AND event = 'created'`, first) != 1 {
		t.Fatalf("exactly one command and one created event: created=%d", created.Load())
	}
	if _, _, err := e.repo.CreateCreditCommand(ctx, uuid.NewString(), 60_000, "no such tenant", operatorSubject); !errors.Is(err, errTenantNotFound) {
		t.Fatalf("an unknown tenant is reported as such: %v", err)
	}
}

func TestDispatchIsAtomicAndRunsOnce(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, err := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "dispatch once", operatorSubject)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var ok, conflict atomic.Int64
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.repo.BeginDispatch(ctx, cmd.ID, secondSubject)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, errCommandState):
				conflict.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || conflict.Load() != 5 {
		t.Fatalf("exactly one dispatcher wins: ok=%d conflict=%d", ok.Load(), conflict.Load())
	}
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_command_events WHERE command_id = $1::uuid AND event = 'dispatch_requested'`, cmd.ID); n != 1 {
		t.Fatalf("one durable dispatch_requested event: %d", n)
	}
	if _, err := e.repo.BeginReconcile(ctx, cmd.ID, operatorSubject); !errors.Is(err, errCommandState) {
		t.Fatalf("a fresh dispatching command may still be in flight: it is not reconcilable yet: %v", err)
	}
	e.exec(`UPDATE platform_admin_credit_commands SET updated_at = now() - interval '3 minutes' WHERE id = $1::uuid`, cmd.ID)
	if _, err := e.repo.BeginReconcile(ctx, cmd.ID, operatorSubject); err != nil {
		t.Fatalf("a stale dispatching command (crash after commit) can be reconciled: %v", err)
	}
	if err := e.repo.FinishCreditCommand(ctx, cmd.ID, operatorSubject, cmdReplayed, "replayed", 200, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := e.repo.GetCreditCommand(ctx, cmd.ID)
	if got.Status != cmdReplayed || got.LastHTTPStatus == nil || *got.LastHTTPStatus != 200 {
		t.Fatalf("%+v", got)
	}
	if _, err := e.repo.BeginReconcile(ctx, cmd.ID, operatorSubject); !errors.Is(err, errCommandState) {
		t.Fatalf("a resolved command cannot be reconciled again: %v", err)
	}
	// Resolved => the tenant may get a new command.
	if _, isNew, err := e.repo.CreateCreditCommand(ctx, e.tenant, 120_000, "second grant", operatorSubject); err != nil || !isNew {
		t.Fatalf("a resolved command no longer blocks the tenant: %v %v", isNew, err)
	}
	list, err := e.repo.ListCreditCommands(ctx, e.tenant, "", 50)
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	draft, _ := e.repo.ListCreditCommands(ctx, e.tenant, cmdDraft, 50)
	if len(draft) != 1 {
		t.Fatalf("status filter: %v", draft)
	}
}

func TestTheEventLogIsAppendOnlyAndCommandsCannotBeForged(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "append only", operatorSubject)
	for _, sql := range []string{
		`UPDATE platform_admin_credit_command_events SET operator = 'x' WHERE command_id = $1::uuid`,
		`DELETE FROM platform_admin_credit_command_events WHERE command_id = $1::uuid`,
	} {
		if _, err := e.admin.Exec(ctx, sql, cmd.ID); err == nil {
			t.Fatalf("%s must be refused", sql)
		}
	}
	if _, err := e.admin.Exec(ctx, `TRUNCATE platform_admin_credit_command_events`); err == nil {
		t.Fatal("truncate must be refused")
	}
	// The grant key is bound to the command id, so a key cannot be chosen.
	if _, err := e.admin.Exec(ctx, `INSERT INTO platform_admin_credit_commands (tenant_id, amount_ms, reason, grant_key, created_by) VALUES ($1::uuid, 60000, 'forged key', 'admin:chosen', 'x')`, e.tenant); err == nil {
		t.Fatal("a command whose key is not admin:<its id> must be refused")
	}
	for name, sql := range map[string]string{
		"zero amount":                     `INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by) VALUES ('77777777-7777-4777-8777-777777777771', $1::uuid, 0, 'zero', 'admin:77777777-7777-4777-8777-777777777771', 'x')`,
		"short reason":                    `INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by) VALUES ('77777777-7777-4777-8777-777777777772', $1::uuid, 1000, 'no', 'admin:77777777-7777-4777-8777-777777777772', 'x')`,
		"reason beyond the ledger column": `INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by) VALUES ('77777777-7777-4777-8777-777777777774', $1::uuid, 1000, repeat('x', 65), 'admin:77777777-7777-4777-8777-777777777774', 'x')`,
		"bad status":                      `INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by, status) VALUES ('77777777-7777-4777-8777-777777777773', $1::uuid, 1000, 'bad status', 'admin:77777777-7777-4777-8777-777777777773', 'x', 'weird')`,
	} {
		if _, err := e.admin.Exec(ctx, sql, e.tenant); err == nil {
			t.Fatalf("%s must be refused by a constraint", name)
		}
	}
}

// The production privilege model: a login that is only a member of the dedicated group role.
func TestTheRestrictedLoginCanRunTheWorkflowAndNothingElse(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	var group string
	if err := e.admin.QueryRow(ctx, `SELECT 'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group); err != nil {
		t.Fatal(err)
	}
	e.exec(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'm4_cmd_login') THEN
			EXECUTE format('CREATE ROLE m4_cmd_login LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE', 'pw');
		END IF;
		EXECUTE format('GRANT %I TO m4_cmd_login', '` + group + `');
	END $$`)
	dropRoleLast(t, e, "m4_cmd_login")
	t.Cleanup(func() { _, _ = e.admin.Exec(context.Background(), `REVOKE `+group+` FROM m4_cmd_login`) })

	u, err := url.Parse(m4TestURL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("m4_cmd_login", "pw")
	login, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)

	if err := validateCommandsRole(ctx, login); err != nil {
		t.Fatalf("the dedicated login passes the role validation: %v", err)
	}
	if err := validateCommandsRole(ctx, e.admin); err == nil {
		t.Fatal("a superuser DSN must be refused")
	}

	repo := &pgRepository{commands: login}
	cmd, isNew, err := repo.CreateCreditCommand(ctx, e.tenant, 60_000, "restricted login", operatorSubject)
	if err != nil || !isNew {
		t.Fatalf("the restricted login creates a command (the tenant FK needs no grant on tenants): %v", err)
	}
	if _, err := repo.BeginDispatch(ctx, cmd.ID, secondSubject); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishCreditCommand(ctx, cmd.ID, secondSubject, cmdGranted, "granted", 200, ""); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`DELETE FROM platform_admin_credit_commands`,
		`UPDATE platform_admin_credit_command_events SET operator = 'x'`,
		`DELETE FROM platform_admin_credit_command_events`,
		`TRUNCATE platform_admin_credit_command_events`,
		`SELECT 1 FROM users LIMIT 1`,
		`SELECT 1 FROM live_credit_ledger_entries LIMIT 1`,
		`INSERT INTO live_credit_ledger_entries (tenant_id) VALUES (gen_random_uuid())`,
		`SELECT 1 FROM platform_admin_audit LIMIT 1`,
	} {
		if _, err := login.Exec(ctx, sql); err == nil {
			t.Fatalf("the restricted login must not be able to run: %s", sql)
		}
	}
	// Extra privilege breaks the validation (a login with any additional grant is refused).
	e.exec(`GRANT SELECT ON tenants TO m4_cmd_login`)
	t.Cleanup(func() { _, _ = e.admin.Exec(context.Background(), `REVOKE SELECT ON tenants FROM m4_cmd_login`) })
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("a login with an extra table privilege must fail the validation")
	}
}

func TestFinishNeverOverwritesAResolvedCommandAndRejectionNeedsAnUnreconciledDispatch(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	// resolved stays resolved
	a, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "finish guard", operatorSubject)
	if _, err := e.repo.BeginDispatch(ctx, a.ID, operatorSubject); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.FinishCreditCommand(ctx, a.ID, operatorSubject, cmdGranted, "granted", 200, ""); err != nil {
		t.Fatal(err)
	}
	for _, late := range []struct{ status, event string }{{cmdPendingReconc, "ambiguous"}, {cmdRejected, "rejected"}, {cmdReplayed, "replayed"}} {
		if err := e.repo.FinishCreditCommand(ctx, a.ID, secondSubject, late.status, late.event, 500, ""); !errors.Is(err, errCommandState) {
			t.Fatalf("a late %s must not overwrite a granted command: %v", late.status, err)
		}
	}
	if got, _ := e.repo.GetCreditCommand(ctx, a.ID); got.Status != cmdGranted {
		t.Fatalf("%s", got.Status)
	}
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_command_events WHERE command_id = $1::uuid AND event IN ('ambiguous','rejected','replayed')`, a.ID); n != 0 {
		t.Fatalf("a refused outcome records no event: %d", n)
	}
	// rejection is only for a dispatch that was never reconciled
	e2 := newM4Env(t)
	b, _, _ := e2.repo.CreateCreditCommand(ctx, e2.tenant, 60_000, "no late rejection", operatorSubject)
	e2.repo.BeginDispatch(ctx, b.ID, operatorSubject)
	e2.exec(`UPDATE platform_admin_credit_commands SET updated_at = now() - interval '3 minutes' WHERE id = $1::uuid`, b.ID)
	if _, err := e2.repo.BeginReconcile(ctx, b.ID, secondSubject); err != nil {
		t.Fatal(err)
	}
	if err := e2.repo.FinishCreditCommand(ctx, b.ID, operatorSubject, cmdRejected, "rejected", 400, ""); !errors.Is(err, errCommandState) {
		t.Fatalf("once reconciled, a rejection (which would unblock the tenant) is refused: %v", err)
	}
}

func TestTheDatabaseGuardsThePayloadAndTheTransitions(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "db guard", operatorSubject)
	for name, sql := range map[string]string{
		"amount":                           `UPDATE platform_admin_credit_commands SET amount_ms = 1 WHERE id = $1::uuid`,
		"reason":                           `UPDATE platform_admin_credit_commands SET reason = 'changed' WHERE id = $1::uuid`,
		"created_by":                       `UPDATE platform_admin_credit_commands SET created_by = 'someone' WHERE id = $1::uuid`,
		"tenant":                           `UPDATE platform_admin_credit_commands SET tenant_id = gen_random_uuid() WHERE id = $1::uuid`,
		"skip dispatch (draft -> granted)": `UPDATE platform_admin_credit_commands SET status = 'granted' WHERE id = $1::uuid`,
	} {
		if _, err := e.admin.Exec(ctx, sql, cmd.ID); err == nil {
			t.Fatalf("changing %s must be refused by the database", name)
		}
	}
	e.repo.BeginDispatch(ctx, cmd.ID, operatorSubject)
	e.repo.FinishCreditCommand(ctx, cmd.ID, operatorSubject, cmdGranted, "granted", 200, "")
	for _, to := range []string{"draft", "dispatching", "pending_reconciliation", "rejected"} {
		if _, err := e.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = $2 WHERE id = $1::uuid`, cmd.ID, to); err == nil {
			t.Fatalf("a granted command cannot move to %s", to)
		}
	}
}

func TestTheRoleValidatorRequiresEveryPrivilegeNotJustOne(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	var group string
	e.admin.QueryRow(ctx, `SELECT 'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group)
	e.exec(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'm4_cmd_login2') THEN
			EXECUTE format('CREATE ROLE m4_cmd_login2 LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE', 'pw');
		END IF;
		EXECUTE format('GRANT %I TO m4_cmd_login2', '` + group + `');
	END $$`)
	dropRoleLast(t, e, "m4_cmd_login2")
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `GRANT INSERT ON platform_admin_credit_commands TO `+group)
		_, _ = e.admin.Exec(context.Background(), `REVOKE `+group+` FROM m4_cmd_login2`)
	})
	u, _ := url.Parse(m4TestURL(t))
	u.User = url.UserPassword("m4_cmd_login2", "pw")
	login, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := validateCommandsRole(ctx, login); err != nil {
		t.Fatalf("the full set passes: %v", err)
	}
	e.exec(`REVOKE INSERT ON platform_admin_credit_commands FROM ` + group)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("a login that lacks INSERT must fail the validation (it would fail at runtime with a 503)")
	}
}

// rejected must still be possible where it is safe, and refused where it is not.
func TestRejectionIsAllowedForAFirstDispatchAndRefusedForAPendingReconciliation(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	a, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "first dispatch refused", operatorSubject)
	if _, err := e.repo.BeginDispatch(ctx, a.ID, operatorSubject); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.FinishCreditCommand(ctx, a.ID, operatorSubject, cmdRejected, "rejected", 400, ""); err != nil {
		t.Fatalf("a clear refusal of a first dispatch is rejected: %v", err)
	}
	if got, _ := e.repo.GetCreditCommand(ctx, a.ID); got.Status != cmdRejected {
		t.Fatalf("%s", got.Status)
	}
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_command_events WHERE command_id = $1::uuid AND event = 'rejected'`, a.ID); n != 1 {
		t.Fatalf("exactly one rejected event: %d", n)
	}
	e2 := newM4Env(t)
	b, _, _ := e2.repo.CreateCreditCommand(ctx, e2.tenant, 60_000, "pending cannot be rejected", operatorSubject)
	e2.repo.BeginDispatch(ctx, b.ID, operatorSubject)
	if err := e2.repo.FinishCreditCommand(ctx, b.ID, operatorSubject, cmdPendingReconc, "ambiguous", 500, "timeout"); err != nil {
		t.Fatal(err)
	}
	if err := e2.repo.FinishCreditCommand(ctx, b.ID, operatorSubject, cmdRejected, "rejected", 400, ""); !errors.Is(err, errCommandState) {
		t.Fatalf("a pending_reconciliation command is never closed as rejected by an outcome write: %v", err)
	}
}

func TestTheRoleValidatorLooksAtEveryNonSystemSchema(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	var group string
	e.admin.QueryRow(ctx, `SELECT 'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group)
	e.exec(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'm4_cmd_login3') THEN
			EXECUTE format('CREATE ROLE m4_cmd_login3 LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE', 'pw');
		END IF;
		EXECUTE format('GRANT %I TO m4_cmd_login3', '` + group + `');
	END $$`)
	dropRoleLast(t, e, "m4_cmd_login3")
	e.exec(`DROP SCHEMA IF EXISTS m4_other CASCADE`)
	e.exec(`CREATE SCHEMA m4_other`)
	e.exec(`CREATE TABLE m4_other.secrets (v text)`)
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DROP SCHEMA IF EXISTS m4_other CASCADE`)
		_, _ = e.admin.Exec(context.Background(), `REVOKE `+group+` FROM m4_cmd_login3`)
	})
	u, _ := url.Parse(m4TestURL(t))
	u.User = url.UserPassword("m4_cmd_login3", "pw")
	login, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := validateCommandsRole(ctx, login); err != nil {
		t.Fatalf("the dedicated login passes while the other schema grants it nothing: %v", err)
	}
	e.exec(`GRANT USAGE ON SCHEMA m4_other TO m4_cmd_login3`)
	e.exec(`GRANT SELECT ON m4_other.secrets TO m4_cmd_login3`)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("SELECT on a table in another schema must fail the validation (the 'no other table' guarantee)")
	}
	e.exec(`REVOKE SELECT ON m4_other.secrets FROM m4_cmd_login3`)
	e.exec(`GRANT CREATE ON SCHEMA m4_other TO m4_cmd_login3`)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("CREATE on any non-system schema must fail the validation")
	}
}

// The database itself refuses `rejected` once a reconcile was requested, and from pending_reconciliation,
// whoever writes (the application role, a replica, the database owner doing a manual closure).
func TestTheDatabaseRefusesRejectionAfterAReconcile(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	mk := func(env *m4Env, reason string) creditCommand {
		c, _, err := env.repo.CreateCreditCommand(ctx, env.tenant, 60_000, reason, operatorSubject)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.repo.BeginDispatch(ctx, c.ID, operatorSubject); err != nil {
			t.Fatal(err)
		}
		return c
	}
	// never reconciled: dispatching -> rejected is allowed (a clear first-dispatch refusal)
	a := mk(e, "fence a")
	if _, err := e.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, a.ID); err != nil {
		t.Fatalf("a never-reconciled dispatching command can be rejected: %v", err)
	}
	// reconciled (the original grant may still commit): never rejected, not even by the owner
	e2 := newM4Env(t)
	b := mk(e2, "fence b")
	e2.exec(`UPDATE platform_admin_credit_commands SET reconcile_requested_at = now() WHERE id = $1::uuid`, b.ID)
	if _, err := e2.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, b.ID); err == nil {
		t.Fatal("a dispatching command that was ever reconciled must not become rejected")
	}
	e2.exec(`UPDATE platform_admin_credit_commands SET status = 'pending_reconciliation' WHERE id = $1::uuid`, b.ID)
	if _, err := e2.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, b.ID); err == nil {
		t.Fatal("a pending_reconciliation command must never become rejected")
	}
	if _, err := e2.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'granted' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatalf("a pending_reconciliation command can still be closed as granted: %v", err)
	}
}

func TestTheRoleValidatorRejectsCrossSchemaSequencesAndFunctions(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	var group string
	e.admin.QueryRow(ctx, `SELECT 'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group)
	e.exec(`DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'm4_cmd_login4') THEN
			EXECUTE format('CREATE ROLE m4_cmd_login4 LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE', 'pw');
		END IF;
		EXECUTE format('GRANT %I TO m4_cmd_login4', '` + group + `');
	END $$`)
	dropRoleLast(t, e, "m4_cmd_login4")
	e.exec(`DROP SCHEMA IF EXISTS m4_other2 CASCADE`)
	e.exec(`CREATE SCHEMA m4_other2`)
	e.exec(`CREATE SEQUENCE m4_other2.s`)
	e.exec(`CREATE FUNCTION m4_other2.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'`)
	e.exec(`REVOKE ALL ON FUNCTION m4_other2.f() FROM PUBLIC`)
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `DROP SCHEMA IF EXISTS m4_other2 CASCADE`)
		_, _ = e.admin.Exec(context.Background(), `REVOKE `+group+` FROM m4_cmd_login4`)
	})
	u, _ := url.Parse(m4TestURL(t))
	u.User = url.UserPassword("m4_cmd_login4", "pw")
	login, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := validateCommandsRole(ctx, login); err != nil {
		t.Fatalf("passes while the other schema grants nothing: %v", err)
	}
	e.exec(`GRANT USAGE ON SCHEMA m4_other2 TO m4_cmd_login4`)
	e.exec(`GRANT USAGE ON SEQUENCE m4_other2.s TO m4_cmd_login4`)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("USAGE on a sequence in another schema must fail the validation")
	}
	e.exec(`REVOKE USAGE ON SEQUENCE m4_other2.s FROM m4_cmd_login4`)
	e.exec(`GRANT EXECUTE ON FUNCTION m4_other2.f() TO m4_cmd_login4`)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("EXECUTE on a SECURITY DEFINER function in another schema must fail the validation")
	}
	e.exec(`REVOKE EXECUTE ON FUNCTION m4_other2.f() FROM m4_cmd_login4`)
	e.exec(`ALTER FUNCTION m4_other2.f() OWNER TO m4_cmd_login4`)
	if err := validateCommandsRole(ctx, login); err == nil {
		t.Fatal("owning any function in a non-system schema must fail the validation")
	}
}

// dropRoleLast registers the role drop FIRST so it runs LAST (t.Cleanup is LIFO): after the test's own
// REVOKEs and after its connection pools are closed. Cluster roles must not outlive the suite.
func dropRoleLast(t *testing.T, e *m4Env, role string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = e.admin.Exec(context.Background(), `REASSIGN OWNED BY `+role+` TO CURRENT_USER`)
		_, _ = e.admin.Exec(context.Background(), `DROP OWNED BY `+role)
		_, _ = e.admin.Exec(context.Background(), `DROP ROLE IF EXISTS `+role)
	})
}

// The race the guard must survive: a close UPDATE that STARTS before a reconcile commits (and therefore waits
// on the row lock) is re-evaluated against the committed fence and refused.
func TestARejectionBlockedOnTheRowLockIsRefusedWhenTheReconcileCommitsFirst(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "lock race", operatorSubject)
	if _, err := e.repo.BeginDispatch(ctx, cmd.ID, operatorSubject); err != nil {
		t.Fatal(err)
	}
	// A: the reconcile, holding the row lock, has recorded its event and the fence but not committed yet.
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM platform_admin_credit_commands WHERE id = $1::uuid FOR UPDATE`, cmd.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_credit_command_events (command_id, operator, event) VALUES ($1::uuid, 'replica-a', 'reconcile_requested')`, cmd.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE platform_admin_credit_commands SET reconcile_requested_at = now() WHERE id = $1::uuid`, cmd.ID); err != nil {
		t.Fatal(err)
	}
	// B: another writer closes the command as rejected; it starts now and blocks on A's row lock.
	done := make(chan error, 1)
	go func() {
		_, err := e.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, cmd.ID)
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for e.count(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE 'UPDATE platform_admin_credit_commands SET status = %'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the closing UPDATE never blocked on the row lock: the race was not set up")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil { // the reconcile commits while B is waiting
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the closing UPDATE that waited on the lock must be refused once the reconcile fence committed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the closing UPDATE did not finish")
	}
	if got, _ := e.repo.GetCreditCommand(ctx, cmd.ID); got.Status != cmdDispatching {
		t.Fatalf("the command stays dispatching: %s", got.Status)
	}
}

func TestTheReconcileFenceIsSetByBeginReconcileAndNeverCleared(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "fence set", operatorSubject)
	e.repo.BeginDispatch(ctx, cmd.ID, operatorSubject)
	e.exec(`UPDATE platform_admin_credit_commands SET updated_at = now() - interval '3 minutes' WHERE id = $1::uuid`, cmd.ID)
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE id = $1::uuid AND reconcile_requested_at IS NULL`, cmd.ID); n != 1 {
		t.Fatal("no fence before a reconcile")
	}
	if _, err := e.repo.BeginReconcile(ctx, cmd.ID, secondSubject); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE id = $1::uuid AND reconcile_requested_at IS NOT NULL`, cmd.ID); n != 1 {
		t.Fatal("BeginReconcile sets the fence in the same transaction as its event")
	}
	if _, err := e.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET reconcile_requested_at = NULL WHERE id = $1::uuid`, cmd.ID); err == nil {
		t.Fatal("the fence can never be cleared")
	}
	if err := e.repo.FinishCreditCommand(ctx, cmd.ID, operatorSubject, cmdRejected, "rejected", 400, ""); !errors.Is(err, errCommandState) {
		t.Fatalf("the application refuses rejected after a reconcile too: %v", err)
	}
}

// A writer that only records the event (an old replica during a rolling deploy) still sets the fence.
func TestARawReconcileEventSetsTheFenceAndBlocksRejection(t *testing.T) {
	e := newM4Env(t)
	ctx := context.Background()
	cmd, _, _ := e.repo.CreateCreditCommand(ctx, e.tenant, 60_000, "raw event", operatorSubject)
	if _, err := e.repo.BeginDispatch(ctx, cmd.ID, operatorSubject); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO platform_admin_credit_command_events (command_id, operator, event) VALUES ($1::uuid, 'old-replica', 'reconcile_requested')`, cmd.ID)
	if n := e.count(`SELECT count(*) FROM platform_admin_credit_commands WHERE id = $1::uuid AND reconcile_requested_at IS NOT NULL`, cmd.ID); n != 1 {
		t.Fatal("the event insert must set the fence")
	}
	if _, err := e.admin.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = 'rejected' WHERE id = $1::uuid`, cmd.ID); err == nil {
		t.Fatal("rejection must be refused after a raw reconcile event")
	}
}
