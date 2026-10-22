package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// M7.3 cost evidence against a real, disposable PostgreSQL with the full migration chain (through 000081):
//
//	LIVENTO_M73_TEST_DATABASE_URL        superuser, used ONLY to seed and inspect
//	LIVENTO_M73_TEST_OWNER_DATABASE_URL  non-superuser, non-BYPASSRLS role that owns the tables (the migrator)
func m73Pool(t *testing.T, key string) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the M7.3 session cost suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_") {
		t.Fatalf("%s must point at a loopback livento_* database", key)
	}
	db, err := pgxpool.New(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func m73Setup(t *testing.T) (admin *pgxpool.Pool, repo domain.SessionCostStore) {
	t.Helper()
	admin = m73Pool(t, "LIVENTO_M73_TEST_DATABASE_URL")
	owner := m73Pool(t, "LIVENTO_M73_TEST_OWNER_DATABASE_URL")
	requireUnprivileged(t, owner)
	return admin, NewPostgresSessionCostRepository(owner)
}

func llmCost(id executioncontract.Identity, key string, in, out int64) domain.SessionCostEvent {
	return domain.SessionCostEvent{
		TenantID: id.TenantID, StreamID: id.BusinessSessionID, RuntimeSessionID: id.RuntimeSessionID, Generation: id.Generation,
		EventID: "uk:" + key, CostKind: "LLM", CostKey: key, Provider: "openai", Model: "gpt-x", UsageSource: "provider",
		InputTokens: &in, OutputTokens: &out, OccurredAt: time.Now().UTC().Truncate(time.Microsecond), ContentHash: strings.Repeat("a", 63) + "1",
	}
}

func costRows(t *testing.T, admin *pgxpool.Pool, id executioncontract.Identity) (rows int, tokens int64) {
	t.Helper()
	if err := admin.QueryRow(context.Background(), `SELECT count(*), coalesce(sum(input_tokens),0)::bigint FROM session_cost_events WHERE tenant_id = $1 AND stream_session_id = $2`,
		id.TenantID, id.BusinessSessionID).Scan(&rows, &tokens); err != nil {
		t.Fatal(err)
	}
	return
}

func TestSessionCostReplayDoesNotDoubleCountAndConflictIsAnError(t *testing.T) {
	admin, repo := m73Setup(t)
	ctx := context.Background()
	id := seedTerminalSession(t, admin).Identity
	ev := llmCost(id, "call-1", 100, 20)

	if out, err := repo.IngestSessionCost(ctx, ev); err != nil || out != domain.SessionCostInserted {
		t.Fatalf("first insert: %v %v", out, err)
	}
	for i := 0; i < 3; i++ {
		if out, err := repo.IngestSessionCost(ctx, ev); err != nil || out != domain.SessionCostDuplicate {
			t.Fatalf("replay %d: %v %v", i, out, err)
		}
	}
	// A fresh envelope (new event id) for the same semantic key and the same content is still a replay.
	again := ev
	again.EventID = "uk:call-1-resent"
	if out, err := repo.IngestSessionCost(ctx, again); err != nil || out != domain.SessionCostDuplicate {
		t.Fatalf("same key, same content, new event id: %v %v", out, err)
	}
	if rows, tokens := costRows(t, admin, id); rows != 1 || tokens != 100 {
		t.Fatalf("replays must not count twice: rows=%d tokens=%d", rows, tokens)
	}
	// Same semantic key, different bytes: a conflict, never a silent DO NOTHING and never an overwrite.
	changed := ev
	more := int64(999)
	changed.InputTokens, changed.ContentHash = &more, strings.Repeat("b", 64)
	if _, err := repo.IngestSessionCost(ctx, changed); !errors.Is(err, domain.ErrSessionCostConflict) {
		t.Fatalf("different content under the same key must conflict, got %v", err)
	}
	// Same event id, different semantic key: also a conflict.
	reused := llmCost(id, "call-2", 1, 1)
	reused.EventID = ev.EventID
	if _, err := repo.IngestSessionCost(ctx, reused); !errors.Is(err, domain.ErrSessionCostConflict) {
		t.Fatalf("event id reused for another key must conflict, got %v", err)
	}
	if rows, tokens := costRows(t, admin, id); rows != 1 || tokens != 100 {
		t.Fatalf("conflicts must not change stored evidence: rows=%d tokens=%d", rows, tokens)
	}
}

func TestSessionCostConcurrentReplayStoresOneRow(t *testing.T) {
	admin, repo := m73Setup(t)
	id := seedTerminalSession(t, admin).Identity
	ev := llmCost(id, "race", 7, 7)
	var wg sync.WaitGroup
	var mu sync.Mutex
	inserted := 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := repo.IngestSessionCost(context.Background(), ev)
			if err != nil {
				t.Errorf("concurrent replay: %v", err)
				return
			}
			if out == domain.SessionCostInserted {
				mu.Lock()
				inserted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if rows, _ := costRows(t, admin, id); rows != 1 || inserted != 1 {
		t.Fatalf("rows=%d inserted=%d, want exactly one", rows, inserted)
	}
}

func TestSessionCostWrongTenantOrIdentityIsRejected(t *testing.T) {
	admin, repo := m73Setup(t)
	ctx := context.Background()
	a := seedTerminalSession(t, admin).Identity
	b := seedTerminalSession(t, admin).Identity
	otherSessionSameTenant := a
	// A second business session of tenant A with its own runtime session.
	sibling := seedSiblingSession(t, admin, a.TenantID)

	cases := map[string]func(*domain.SessionCostEvent){
		"tenant B claims tenant A's session": func(e *domain.SessionCostEvent) { e.TenantID = b.TenantID },
		"tenant A claims tenant B's session": func(e *domain.SessionCostEvent) {
			e.StreamID, e.RuntimeSessionID, e.Generation = b.BusinessSessionID, b.RuntimeSessionID, b.Generation
		},
		"unknown business session":                func(e *domain.SessionCostEvent) { e.StreamID = uuid.NewString() },
		"runtime session of another session":      func(e *domain.SessionCostEvent) { e.RuntimeSessionID = sibling.RuntimeSessionID },
		"unknown runtime session":                 func(e *domain.SessionCostEvent) { e.RuntimeSessionID = "rt-nope" },
		"stale or foreign generation":             func(e *domain.SessionCostEvent) { e.Generation = uuid.NewString() },
		"business session of the sibling session": func(e *domain.SessionCostEvent) { e.StreamID = sibling.BusinessSessionID },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ev := llmCost(otherSessionSameTenant, "bad-"+uuid.NewString(), 5, 5)
			mutate(&ev)
			if _, err := repo.IngestSessionCost(ctx, ev); !errors.Is(err, domain.ErrSessionCostRejected) {
				t.Fatalf("want rejection, got %v", err)
			}
		})
	}
	var n int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM session_cost_events WHERE tenant_id = ANY($1::uuid[])`, []string{a.TenantID, b.TenantID}).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rejected events must leave no row: n=%d err=%v", n, err)
	}
}

// seedSiblingSession adds a second business session (and runtime session) to an existing tenant.
func seedSiblingSession(t *testing.T, admin *pgxpool.Pool, tenant string) executioncontract.Identity {
	t.Helper()
	ctx := context.Background()
	var host, cfg string
	if err := admin.QueryRow(ctx, `SELECT h.id::text, c.id::text FROM ai_hosts h JOIN ai_host_configs c ON c.ai_host_id = h.id WHERE h.tenant_id = $1 LIMIT 1`, tenant).Scan(&host, &cfg); err != nil {
		t.Fatal(err)
	}
	stream, gen := uuid.NewString(), uuid.NewString()
	runtime := "rt-" + stream
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
			VALUES ($1, $2, $3, $4, 'sibling', 'acct', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, []any{stream, tenant, host, cfg}},
		{`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
			VALUES ($1, $2, $3, $4, $5, $7, repeat('a', 64), 'active', jsonb_build_object('execution_generation', $6::text))`, []any{tenant, stream, host, cfg, runtime, gen, "k-" + stream}},
	} {
		if _, err := admin.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return executioncontract.Identity{TenantID: tenant, BusinessSessionID: stream, RuntimeSessionID: runtime, Generation: gen}
}

func TestSessionCostTwoParallelSessionsSumSeparatelyAndByTenant(t *testing.T) {
	admin, repo := m73Setup(t)
	ctx := context.Background()
	a := seedTerminalSession(t, admin).Identity
	b := seedTerminalSession(t, admin).Identity
	var wg sync.WaitGroup
	for _, id := range []executioncontract.Identity{a, b} {
		for i, tokens := range []int64{10, 20, 30} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := repo.IngestSessionCost(ctx, llmCost(id, "call-"+id.RuntimeSessionID+"-"+string(rune('a'+i)), tokens, 1)); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	for _, id := range []executioncontract.Identity{a, b} {
		if rows, tokens := costRows(t, admin, id); rows != 3 || tokens != 60 {
			t.Fatalf("session %s: rows=%d tokens=%d, want 3/60", id.BusinessSessionID, rows, tokens)
		}
	}
	// The same cost_key in two tenants is two rows: uniqueness is per tenant.
	same := "shared-key"
	for _, id := range []executioncontract.Identity{a, b} {
		if out, err := repo.IngestSessionCost(ctx, llmCost(id, same, 1, 1)); err != nil || out != domain.SessionCostInserted {
			t.Fatalf("same key in another tenant: %v %v", out, err)
		}
	}
}

// RLS is ENABLE (not FORCE): the owner bypasses it, so the policy is proven with a tenant-scoped, non-owner role.
func TestSessionCostRowLevelSecurityIsolatesTenantScopedRoles(t *testing.T) {
	admin, repo := m73Setup(t)
	ctx := context.Background()
	a := seedTerminalSession(t, admin).Identity
	b := seedTerminalSession(t, admin).Identity
	for _, id := range []executioncontract.Identity{a, b} {
		if _, err := repo.IngestSessionCost(ctx, llmCost(id, "rls", 1, 1)); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{`CREATE ROLE m73_rls_probe NOLOGIN NOSUPERUSER NOBYPASSRLS`, `GRANT SELECT ON session_cost_events TO m73_rls_probe`, `SET LOCAL ROLE m73_rls_probe`} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	count := func() (n int) {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM session_cost_events WHERE tenant_id = ANY($1::uuid[])`, []string{a.TenantID, b.TenantID}).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	if n := count(); n != 0 {
		t.Fatalf("no tenant context must see nothing, saw %d", n)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, a.TenantID); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("tenant A context must see exactly its own row, saw %d", n)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO session_cost_events (tenant_id, stream_session_id, runtime_session_id, generation, event_id, cost_kind, cost_key, usage_source, seconds, occurred_at, content_hash)
		VALUES ($1, $2, 'x', 'y', 'e', 'AVATAR', 'k', 'measured', 1, now(), repeat('c', 64))`, a.TenantID, a.BusinessSessionID); err == nil {
		t.Fatal("a tenant-scoped role has no INSERT grant")
	}
}

// A cost event is evidence, never billing: it creates no vendor-cost ledger row, no live-credit row, and the live
// credit intake (which reads webhook claims) does not pick up an ai.cost.reported claim.
func TestSessionCostIsNotBillingOrLiveCredit(t *testing.T) {
	admin, repo := m73Setup(t)
	ctx := context.Background()
	id := seedTerminalSession(t, admin).Identity
	ev := llmCost(id, "billing-check-"+uuid.NewString(), 500, 500)
	if _, err := repo.IngestSessionCost(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO webhook_events (source, event_id, event_type, tenant_id, stream_id, ai_session_id, signature_valid, payload_hash)
		VALUES ('ai_runtime', $1, 'ai.cost.reported', $2, $3, $4, true, repeat('d', 64))`, ev.EventID, id.TenantID, id.BusinessSessionID, id.RuntimeSessionID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"billing_usage_events", "billing_usage_ledger_entries", "live_credit_ledger_entries", "live_credit_evidence_intake"} {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, id.TenantID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s must hold no row for a cost event: n=%d err=%v", table, n, err)
		}
	}
	var pending int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM live_credit_pending_evidence_v1(500) WHERE event_id = $1`, ev.EventID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("live credit intake must ignore ai.cost.reported: pending=%d err=%v", pending, err)
	}
}
