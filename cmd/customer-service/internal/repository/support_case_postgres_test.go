package repository_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
)

func requireM4Postgres(t *testing.T) {
	t.Helper()
	if os.Getenv("LIVENTO_028_TEST_DATABASE_URL") == "" {
		if os.Getenv("LIVENTO_M4_REQUIRE_POSTGRES") == "1" {
			t.Fatal("BLOCKED_BY_ENV: isolated PostgreSQL unavailable; this is not integration PASS")
		}
		t.Skip("BLOCKED_BY_ENV: run with isolated LIVENTO_028_TEST_DATABASE_URL; no integration proof")
	}
}

func TestM4SupportPostgresAtomicReplayConcurrencyConsent(t *testing.T) {
	requireM4Postgres(t)
	db := repository.ProfileTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	user, tenant, feedback, id := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, sql, args...); e != nil {
			t.Fatalf("support fixture/verification failed: %v", e)
		}
	}
	exec(`INSERT INTO public.users(id,email,password_hash) VALUES($1,$2,'TEST_ONLY')`, user, user+"@invalid.test")
	exec(`INSERT INTO public.tenants(id,name,slug,created_by) VALUES($1::uuid,'M4 Test Workspace',($1::uuid)::text,$2::uuid)`, tenant, user)
	exec(`INSERT INTO public.tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	exec(`INSERT INTO public.customer_feedback(id,user_id,tenant_id,category,message,allow_follow_up,created_at) VALUES($1,$2,$3,'support','SOURCE_MESSAGE_MUST_STAY_PRIVATE',false,TIMESTAMPTZ '2000-01-01T00:00:00Z')`, feedback, user, tenant)
	actor := admincommand.Actor{Subject: uuid.NewString(), Session: uuid.NewString()}
	key := uuid.NewString()
	u := usecase.NewSupportCases(repository.NewPostgresRepository(db), time.Now)
	in := domain.SupportCommand{Action: "create", RequesterID: user, TenantID: tenant, FeedbackID: feedback, Category: "support", Priority: "normal", Title: "Assistance requested", Summary: "Review requested", Purpose: "support_request"}
	if _, e := u.Command(ctx, actor, id, key, in); !errors.Is(e, domain.ErrForbidden) {
		t.Fatalf("non-consenting conversion: %v", e)
	}
	var count int
	if e := db.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_command_receipts WHERE operator_subject=$1`, actor.Subject).Scan(&count); e != nil || count != 0 {
		t.Fatal("denied conversion wrote receipt")
	}
	exec(`UPDATE public.customer_feedback SET allow_follow_up=true WHERE id=$1`, feedback)
	// Race exact duplicate keys: one mutation, both return the same snapshot.
	type result struct {
		c domain.SupportCase
		e error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	startCreate := make(chan struct{})
	for range 2 {
		wg.Go(func() { <-startCreate; c, e := u.Command(ctx, actor, id, key, in); results <- result{c, e} })
	}
	close(startCreate)
	wg.Wait()
	close(results)
	var original domain.SupportCase
	for r := range results {
		if r.e != nil {
			t.Fatal(r.e)
		}
		if original.ID != "" && !reflect.DeepEqual(original, r.c) {
			t.Fatal("concurrent retry changed result")
		}
		original = r.c
	}
	if e := db.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_case_events WHERE case_id=$1`, id).Scan(&count); e != nil || count != 1 {
		t.Fatal("duplicate create history")
	}
	in.Priority = "urgent"
	if _, e := u.Command(ctx, actor, id, key, in); !errors.Is(e, admincommand.ErrConflict) {
		t.Fatal("same key conflicting payload accepted")
	}
	in.Priority = "normal"
	v := int64(1)
	change := domain.SupportCommand{Action: "priority", Priority: "high", ExpectedVersion: &v, Purpose: "support_request"}
	failures := make(chan error, 2)
	startChange := make(chan struct{})
	for range 2 {
		wg.Go(func() { <-startChange; _, e := u.Command(ctx, actor, id, uuid.NewString(), change); failures <- e })
	}
	close(startChange)
	wg.Wait()
	close(failures)
	passed, conflicts := 0, 0
	for e := range failures {
		if e == nil {
			passed++
		} else if errors.Is(e, admincommand.ErrConflict) {
			conflicts++
		} else {
			t.Fatal(e)
		}
	}
	if passed != 1 || conflicts != 1 {
		t.Fatalf("CAS winners=%d conflicts=%d", passed, conflicts)
	}
	replay, e := u.Command(ctx, actor, id, key, in)
	if e != nil || !reflect.DeepEqual(original, replay) {
		t.Fatal("retry after later update lost original snapshot")
	}
	if e = db.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_case_events WHERE case_id=$1`, id).Scan(&count); e != nil || count != 2 {
		t.Fatal("CAS history not exactly once")
	}
	var versions []int64
	if e = db.QueryRow(ctx, `SELECT array_agg(version ORDER BY version) FROM public.customer_support_case_events WHERE case_id=$1`, id).Scan(&versions); e != nil || !reflect.DeepEqual(versions, []int64{1, 2}) {
		t.Fatalf("concurrent versions=%v error=%v", versions, e)
	}
	if e = db.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_command_receipts WHERE operator_subject=$1`, actor.Subject).Scan(&count); e != nil || count != 2 {
		t.Fatal("conflicting/retried commands duplicated receipts")
	}
	for _, sql := range []string{
		`UPDATE public.customer_support_case_events SET kind='create' WHERE case_id=$1`,
		`DELETE FROM public.customer_support_case_events WHERE case_id=$1`,
		`UPDATE public.customer_support_command_receipts SET result='{}'::jsonb WHERE operator_subject=$1`,
		`DELETE FROM public.customer_support_command_receipts WHERE operator_subject=$1`,
	} {
		arg := id
		if strings.Contains(sql, "command_receipts") {
			arg = actor.Subject
		}
		_, e := db.Exec(ctx, sql, arg)
		assertM4AppendOnly(t, e)
	}
	// TRUNCATE checks run behind savepoints and roll back in the isolated database.
	tx, e := db.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	for _, table := range []string{"customer_support_case_events", "customer_support_command_receipts"} {
		if _, e = tx.Exec(ctx, "SAVEPOINT immutable"); e != nil {
			t.Fatal(e)
		}
		_, e = tx.Exec(ctx, "TRUNCATE public."+table)
		assertM4AppendOnly(t, e)
		if _, e = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT immutable"); e != nil {
			t.Fatal(e)
		}
	}
	// Inject a receipt failure after state and history writes. All must roll back.
	if _, e = tx.Exec(ctx, `CREATE FUNCTION pg_temp.m4_fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test receipt failure'; END $$; CREATE TRIGGER m4_fail_receipt BEFORE INSERT ON public.customer_support_command_receipts FOR EACH ROW EXECUTE FUNCTION pg_temp.m4_fail_receipt()`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, "SAVEPOINT mutation"); e != nil {
		t.Fatal(e)
	}
	v = 2
	change.Priority = "urgent"
	if _, e = usecase.NewSupportCases(repository.NewPostgresRepository(tx), time.Now).Command(ctx, actor, id, uuid.NewString(), change); e == nil {
		t.Fatal("injected receipt failure accepted")
	}
	if _, e = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT mutation"); e != nil {
		t.Fatal(e)
	}
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM public.customer_support_cases WHERE id=$1`, id).Scan(&version); e != nil || version != 2 {
		t.Fatal("receipt failure left state mutation")
	}
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_case_events WHERE case_id=$1`, id).Scan(&count); e != nil || count != 2 {
		t.Fatal("receipt failure left history mutation")
	}
}

func assertM4AppendOnly(t *testing.T, err error) {
	t.Helper()
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "P0001" || pgerr.Message != "platform admin audit is append-only" {
		t.Fatalf("expected shared append-only trigger rejection, got %v", err)
	}
}

func TestM4SupportPostgresDBGuardsAndLifecycle(t *testing.T) {
	requireM4Postgres(t)
	db := repository.ProfileTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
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
	user, other, tenant, otherTenant, feedback, inquiry, conversation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, u := range []string{user, other} {
		exec(`INSERT INTO public.users(id,email,password_hash) VALUES($1,$2,'TEST_ONLY')`, u, u+"@invalid.test")
	}
	for _, tenantID := range []string{tenant, otherTenant} {
		exec(`INSERT INTO public.tenants(id,name,slug,created_by) VALUES($1::uuid,'M4 Workspace',($1::uuid)::text,$2::uuid)`, tenantID, user)
		exec(`INSERT INTO public.tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenantID, user)
		exec(`INSERT INTO public.tenant_members(tenant_id,user_id,role) VALUES($1,$2,'member')`, tenantID, other)
	}
	exec(`INSERT INTO public.customer_feedback(id,user_id,tenant_id,category,message,allow_follow_up) VALUES($1,$2,$3,'support','PRIVATE_SOURCE_MESSAGE',false)`, feedback, user, tenant)
	exec(`INSERT INTO public.customer_inquiries(id,user_id,full_name,email,phone,topic,message) VALUES($1,$2,'PRIVATE_NAME','private@invalid.test','+84901234567','Support','PRIVATE_SOURCE_MESSAGE')`, inquiry, other)
	exec(`INSERT INTO public.support_conversations(id,user_id,guest_token_hash,email) VALUES($1,$2,decode(repeat('ab',32),'hex'),'private@invalid.test')`, conversation, other)
	actor := admincommand.Actor{Subject: uuid.NewString(), Session: uuid.NewString()}
	in := domain.SupportCommand{Action: "create", RequesterID: user, TenantID: tenant, FeedbackID: feedback, Category: "support", Priority: "normal", Title: "Help requested", Summary: "Review requested", Purpose: "support_request"}
	c, err := domain.NewSupportCase(uuid.NewString(), in, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Call Save directly: these assertions bypass usecase validation and prove
	// migration 74 itself rejects bad origin/consent/state at the repository boundary.
	reject := func(name string, mutate func() error) {
		t.Helper()
		exec("SAVEPOINT m4_guard")
		err := mutate()
		var pgerr *pgconn.PgError
		if !errors.As(err, &pgerr) || pgerr.Code != "23514" {
			t.Fatalf("%s: expected DB guard 23514, got %v", name, err)
		}
		exec("ROLLBACK TO SAVEPOINT m4_guard")
	}
	direct := repository.NewSupportTxForTest(tx)
	reject("nonconsenting feedback", func() error { return direct.Save(ctx, c, true) })
	exec(`UPDATE public.customer_feedback SET allow_follow_up=true WHERE id=$1`, feedback)
	wrong := c
	wrong.RequesterID = other
	reject("feedback requester mismatch", func() error { return direct.Save(ctx, wrong, true) })
	wrong = c
	wrong.TenantID = otherTenant
	reject("feedback workspace mismatch", func() error { return direct.Save(ctx, wrong, true) })
	exec(`DELETE FROM public.tenant_members WHERE tenant_id=$1 AND user_id=$2`, otherTenant, user)
	wrong = c
	wrong.FeedbackID = ""
	wrong.TenantID = otherTenant
	reject("requester outside workspace", func() error { return direct.Save(ctx, wrong, true) })
	wrong = c
	wrong.FeedbackID = ""
	wrong.InquiryID = inquiry
	reject("inquiry requester mismatch", func() error { return direct.Save(ctx, wrong, true) })
	wrong = c
	wrong.FeedbackID = ""
	wrong.ConversationID = conversation
	reject("conversation requester mismatch", func() error { return direct.Save(ctx, wrong, true) })
	u := usecase.NewSupportCases(repository.NewPostgresRepository(tx), time.Now)
	for _, bad := range []domain.SupportCommand{
		{Action: "create", RequesterID: other, TenantID: tenant, FeedbackID: feedback, Category: "support", Priority: "normal", Title: "Help requested", Summary: "Review requested", Purpose: "support_request"},
		{Action: "create", RequesterID: user, TenantID: otherTenant, Category: "support", Priority: "normal", Title: "Help requested", Summary: "Review requested", Purpose: "support_request"},
	} {
		if _, err = u.Command(ctx, actor, uuid.NewString(), uuid.NewString(), bad); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("owner origin validation: %v", err)
		}
	}
	current, err := u.Command(ctx, actor, c.ID, uuid.NewString(), in)
	if err != nil {
		t.Fatal(err)
	}
	reject("illegal new to pending", func() error {
		_, err := tx.Exec(ctx, `UPDATE public.customer_support_cases SET status='pending',version=version+1 WHERE id=$1`, c.ID)
		return err
	})
	reject("stale DB version", func() error {
		_, err := tx.Exec(ctx, `UPDATE public.customer_support_cases SET priority='high' WHERE id=$1`, c.ID)
		return err
	})
	stale := current
	stale.Priority = "high"
	if err = direct.Save(ctx, stale, false); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatalf("repository stale CAS: %v", err)
	}
	v := current.Version
	if _, err = u.Command(ctx, actor, c.ID, uuid.NewString(), domain.SupportCommand{Action: "status", Status: "pending", ExpectedVersion: &v, Purpose: "support_request"}); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatalf("owner illegal transition: %v", err)
	}
	for _, status := range []string{"open", "pending", "resolved", "closed"} {
		v = current.Version
		command := domain.SupportCommand{Action: "status", Status: status, ExpectedVersion: &v, Purpose: "support_request"}
		if status == "resolved" {
			command.ResolutionCode = "solved"
			command.ResolutionSummary = "Issue addressed"
		}
		current, err = u.Command(ctx, actor, c.ID, uuid.NewString(), command)
		if err != nil {
			t.Fatalf("sequential %s: %v", status, err)
		}
		if status == "open" {
			if _, err = u.Command(ctx, actor, c.ID, uuid.NewString(), command); !errors.Is(err, admincommand.ErrConflict) {
				t.Fatalf("owner stale version: %v", err)
			}
		}
	}
	reject("closed case mutation", func() error {
		_, err := tx.Exec(ctx, `UPDATE public.customer_support_cases SET priority='high',version=version+1 WHERE id=$1`, c.ID)
		return err
	})
	var versions []int64
	if err = tx.QueryRow(ctx, `SELECT array_agg(version ORDER BY version) FROM public.customer_support_case_events WHERE case_id=$1`, c.ID).Scan(&versions); err != nil || !reflect.DeepEqual(versions, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("lifecycle versions=%v error=%v", versions, err)
	}
	var receipts int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM public.customer_support_command_receipts WHERE operator_subject=$1`, actor.Subject).Scan(&receipts); err != nil || receipts != 5 {
		t.Fatalf("rejected commands wrote receipts: count=%d error=%v", receipts, err)
	}
	var binding bool
	if err = tx.QueryRow(ctx, `SELECT count(*)=2 FROM pg_trigger WHERE tgrelid='public.customer_support_case_events'::regclass AND NOT tgisinternal AND tgfoid='public.platform_admin_audit_append_only()'::regprocedure`).Scan(&binding); err != nil || !binding {
		t.Fatal("events are not bound to the pre-73 append-only helper")
	}
}

func TestM4SupportPostgresOrdinaryOwnerWritesWithRLS(t *testing.T) {
	requireM4Postgres(t)
	db := repository.ProfileTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tx, e := db.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := tx.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	user := uuid.NewString()
	exec(`INSERT INTO public.users(id,email,password_hash) VALUES($1,$2,'TEST_ONLY')`, user, user+"@invalid.test")
	tenant, feedback := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO public.tenants(id,name,slug,created_by) VALUES($1::uuid,'Owner workspace',($1::uuid)::text,$2::uuid)`, tenant, user)
	exec(`INSERT INTO public.tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	exec(`INSERT INTO public.customer_feedback(id,user_id,tenant_id,category,message,allow_follow_up) VALUES($1,$2,$3,'support','PRIVATE_SOURCE_MESSAGE',true)`, feedback, user, tenant)
	// Production's owning source role retains table ownership after migration 74.
	// Prove writes using a nonsuperuser without BYPASSRLS, never the admin reader.
	role := "m4_owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{role}.Sanitize()
	exec("CREATE ROLE " + quoted + " NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEROLE NOCREATEDB")
	exec("GRANT USAGE,CREATE ON SCHEMA public TO " + quoted)
	for _, table := range []string{"customer_support_cases", "customer_support_case_events", "customer_support_command_receipts", "customer_feedback", "tenant_members"} {
		exec("ALTER TABLE public." + table + " OWNER TO " + quoted)
	}
	exec("SET LOCAL ROLE " + quoted)
	var privileged bool
	if e = tx.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname=current_user`).Scan(&privileged); e != nil || privileged {
		t.Fatal("owner test is privileged")
	}
	actor := admincommand.Actor{Subject: uuid.NewString(), Session: uuid.NewString()}
	id := uuid.NewString()
	in := domain.SupportCommand{Action: "create", RequesterID: user, TenantID: tenant, FeedbackID: feedback, Category: "support", Priority: "normal", Title: "Owner write test", Summary: "Owning service mutation", Purpose: "support_request"}
	u := usecase.NewSupportCases(repository.NewPostgresRepository(tx), time.Now)
	if _, e = u.Command(ctx, actor, id, uuid.NewString(), in); e != nil {
		t.Fatalf("RLS blocked owning customer-service: %v", e)
	}
	v := int64(1)
	if _, e = u.Command(ctx, actor, id, uuid.NewString(), domain.SupportCommand{Action: "status", Status: "open", ExpectedVersion: &v, Purpose: "support_request"}); e != nil {
		t.Fatalf("RLS blocked owner update: %v", e)
	}
	var cases, events, receipts int
	if e = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM public.customer_support_cases WHERE id=$1),(SELECT count(*) FROM public.customer_support_case_events WHERE case_id=$1),(SELECT count(*) FROM public.customer_support_command_receipts WHERE operator_subject=$2)`, id, actor.Subject).Scan(&cases, &events, &receipts); e != nil || cases != 1 || events != 2 || receipts != 2 {
		t.Fatal("owner case/event/receipt write mismatch")
	}
}
