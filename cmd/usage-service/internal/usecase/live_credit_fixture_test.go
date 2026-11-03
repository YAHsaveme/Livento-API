package usecase_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/repository"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// P0-FB-018 S2-S4 against a real, disposable PostgreSQL with the whole migration chain applied
// (through 000094).
//
//	LIVENTO_018_TEST_DATABASE_URL      superuser, used ONLY to seed, reset and inspect
//	LIVENTO_018_TEST_APP_DATABASE_URL  non-superuser, NOBYPASSRLS role that runs the code under
//	                                   test, granted exactly what docs/runbooks/live-credit-ledger.md lists
//
// Both must point at a loopback livento_018_* database. The suite skips only when the variables
// are unset; CI without a database therefore reports it skipped, and the run recorded in the PR
// body is a real one.

var lcT0 = time.Date(2026, 10, 2, 3, 0, 0, 0, time.UTC)

func lcURL(t *testing.T, key string) string {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the P0-FB-018 Live Credit Postgres suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_018_") {
		t.Fatalf("%s must point at a loopback livento_018_* database", key)
	}
	return raw
}

func lcPool(t *testing.T, key string, conns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(lcURL(t, key))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = conns
	db, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// The grant set the runbook documents for the usage-service role. The suite applies it, so a
// passing run proves that set is sufficient.
var appGrants = []string{
	`GRANT SELECT,INSERT,UPDATE ON live_credit_lot_accounts,live_credit_lots,live_credit_lot_sessions TO %[1]s`,
	`GRANT SELECT,INSERT,DELETE ON live_credit_lot_allocations,live_credit_lot_allocation_segments TO %[1]s`,
	`GRANT SELECT, INSERT ON live_credit_evidence_intake, live_credit_ledger_entries, live_credit_health_observations TO %[1]s`,
	`GRANT SELECT, INSERT, UPDATE ON live_credit_session_meters, live_credit_leases TO %[1]s`,
	`GRANT EXECUTE ON FUNCTION live_credit_pending_evidence_v1(integer), live_credit_bind_v1(text), live_credit_open_meters_v1(integer) TO %[1]s`,
	// API-5 (migration 000094): the intake defers rows it cannot decide yet.
	`GRANT EXECUTE ON FUNCTION live_credit_defer_evidence_v1(uuid) TO %[1]s`,
	`GRANT SELECT ON p0_media_evidence_v1, p0_media_sessions, p0_media_health_intervals TO %[1]s`,
	// P0-FB-020: settlement bounds a lost Runtime at its last liveness, read from the 019 terminal table.
	`GRANT SELECT ON ai_runtime_terminal_outcomes TO %[1]s`,
}

type fakeMedia struct {
	mu sync.Mutex
	m  map[domain.LiveCreditIdentity]*domain.LiveCreditMedia
}

func (f *fakeMedia) MediaEvidence(_ context.Context, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[id], nil
}

func (f *fakeMedia) set(id domain.LiveCreditIdentity, m *domain.LiveCreditMedia) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[id] = m
}

type lcEnv struct {
	t          *testing.T
	admin, app *pgxpool.Pool
	repo       *repository.PostgresLiveCreditRepository
	media      *fakeMedia
	cfg        usecase.LiveCreditConfig
	mu         sync.Mutex
	now        time.Time
	settlement *usecase.LiveCreditSettlement
	intake     *usecase.LiveCreditIntake
	leases     *usecase.LiveCreditLeases
}

func newLCEnv(t *testing.T, mutate func(*usecase.LiveCreditConfig)) *lcEnv {
	t.Helper()
	e := &lcEnv{t: t, admin: lcPool(t, "LIVENTO_018_TEST_DATABASE_URL", 4), app: lcPool(t, "LIVENTO_018_TEST_APP_DATABASE_URL", 12),
		media: &fakeMedia{m: map[domain.LiveCreditIdentity]*domain.LiveCreditMedia{}}, now: lcT0,
		cfg: usecase.LiveCreditConfig{BillingStartEnabled: true, ClosingReserveMS: 120000, LeaseMS: 60000, ReconciliationWait: 10 * time.Minute, IntakeBatch: 200}}
	if mutate != nil {
		mutate(&e.cfg)
	}
	ctx := context.Background()
	var super, bypass bool
	var role string
	if err := e.app.QueryRow(ctx, `SELECT rolsuper, rolbypassrls, current_user FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass, &role); err != nil {
		t.Fatal(err)
	}
	if super || bypass {
		t.Fatalf("the app role must be NOSUPERUSER NOBYPASSRLS (super=%v bypass=%v): RLS checks would pass vacuously", super, bypass)
	}
	for _, g := range appGrants {
		if _, err := e.admin.Exec(ctx, strings.ReplaceAll(g, "%[1]s", role)); err != nil {
			t.Fatalf("%s: %v", g, err)
		}
	}
	// Tests share one database and every pass scans all pending rows: start each from a clean slate.
	// The append-only triggers (row and TRUNCATE) are disabled for this cleanup only, by a superuser
	// session in replica mode; nothing but a test may do this.
	e.resetLiveCreditTables()
	e.exec(`DELETE FROM webhook_events WHERE source = 'ai_runtime'`)
	e.build()
	return e
}

// build creates fresh service objects over the same database: calling it again models a restart.
func (e *lcEnv) build() {
	e.repo = repository.NewPostgresLiveCreditRepository(e.app)
	clock := func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
	e.settlement = usecase.NewLiveCreditSettlement(e.repo, e.media, e.cfg, clock)
	e.intake = usecase.NewLiveCreditIntake(e.repo, e.settlement, e.cfg, clock, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	e.leases = usecase.NewLiveCreditLeases(e.repo, e.settlement, e.media, e.cfg, clock)
}

func (e *lcEnv) at(sec int) time.Time { return lcT0.Add(time.Duration(sec) * time.Second) }

func (e *lcEnv) setNow(sec int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.at(sec)
}

func (e *lcEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// makeRetriesDue moves every deferred evidence row's retry time (database clock) into the past.
func (e *lcEnv) makeRetriesDue() {
	e.exec(`UPDATE live_credit_evidence_retry SET next_attempt_at = now() - interval '1 second'`)
}

func (e *lcEnv) pass() usecase.LiveCreditPassStats {
	e.t.Helper()
	stats, err := e.intake.RunOnce(context.Background())
	if err != nil {
		e.t.Fatalf("pass: %v", err)
	}
	return stats
}

type lcSession struct {
	domain.LiveCreditIdentity
	host, config string
}

// seedSession creates a tenant with a stream session and the runtime-session row the API binds.
func (e *lcEnv) seedSession() lcSession { return e.seedSessionFor(uuid.NewString()) }

func (e *lcEnv) seedSessionFor(tenant string) lcSession {
	e.t.Helper()
	owner, host, config, stream, generation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), "g-"+uuid.NewString()[:8]
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@018.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, owner)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	s := lcSession{host: host, config: config}
	s.LiveCreditIdentity = domain.LiveCreditIdentity{TenantID: tenant, BusinessSessionID: stream, RuntimeSessionID: "rt-" + stream, Generation: generation}
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, '018', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, tenant, host, config)
	e.bind(s)
	return s
}

func (e *lcEnv) bind(s lcSession) {
	e.exec(`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
		VALUES ($1, $2, $3, $4, $5, $7, repeat('a', 64), 'active', jsonb_build_object('execution_contract', 'p0.execution.v1', 'execution_generation', $6::text))`,
		s.TenantID, s.BusinessSessionID, s.host, s.config, s.RuntimeSessionID, s.Generation, "k-"+s.BusinessSessionID)
}

// A second session of the same tenant (concurrent sessions).
func (e *lcEnv) seedSecondSession(first lcSession) lcSession {
	e.t.Helper()
	stream, generation := uuid.NewString(), "g-"+uuid.NewString()[:8]
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, '018b', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, first.TenantID, first.host, first.config)
	s := first
	s.BusinessSessionID, s.RuntimeSessionID, s.Generation = stream, "rt-"+stream, generation
	e.bind(s)
	return s
}

type evSpec struct {
	kind, intervalKind, boundary, opening, reason, health, mediaID, commandID string
	seq                                                                       int64
	execSeq                                                                   *int64
	at                                                                        time.Time
}

func (e *lcEnv) phase(name string, seq int64, sec int) evSpec {
	return evSpec{kind: "phase_changed", intervalKind: "phase:" + name, boundary: "start", seq: seq, at: e.at(sec)}
}
func (e *lcEnv) broadcast(seq int64, sec int, mediaID string) evSpec {
	return evSpec{kind: "first_ai_broadcast", intervalKind: "ai_live", boundary: "start", seq: seq, at: e.at(sec), mediaID: mediaID}
}
func (e *lcEnv) terminal(seq int64, sec int, reason string) evSpec {
	return evSpec{kind: "terminal", intervalKind: "terminal", boundary: "point", seq: seq, at: e.at(sec), reason: reason}
}
func (e *lcEnv) hold(seq int64, sec int, cmd string, start bool) evSpec {
	s := evSpec{kind: "hold_started", intervalKind: "hold", boundary: "start", opening: cmd, commandID: cmd, seq: seq, at: e.at(sec)}
	if !start {
		s.kind, s.boundary = "hold_ended", "end"
	}
	return s
}
func (e *lcEnv) unusableStart(seq int64, execSeq int64, sec int, health string) evSpec {
	return evSpec{kind: "unusable_started", intervalKind: "unusable", boundary: "start", opening: itoa(execSeq), execSeq: &execSeq, health: health, seq: seq, at: e.at(sec)}
}

// unusableEnd repeats its start's interval id (opening_ref = the start's execution sequence).
func (e *lcEnv) unusableEnd(seq int64, startExecSeq int64, sec int, health string) evSpec {
	return evSpec{kind: "unusable_ended", intervalKind: "unusable", boundary: "end", opening: itoa(startExecSeq), health: health, seq: seq, at: e.at(sec)}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func (e *lcEnv) envelope(id domain.LiveCreditIdentity, s evSpec) (eventID string, body []byte) {
	interval := domain.LiveCreditIntervalID(id, s.intervalKind, s.opening)
	eventID = domain.LiveCreditEventID(id, s.kind, interval)
	stamp := s.at.UTC().Format("2006-01-02T15:04:05.000000Z")
	payload := map[string]any{
		"schema": domain.LiveCreditEvidenceSchema, "execution_contract_version": "p0.execution.v1", "usage_sequence": s.seq,
		"kind": s.kind, "occurred_at": stamp, "health_source": orDefault(s.health, "runtime"), "reason_code": s.reason, "producer_id": "runtime",
		"identity": map[string]any{"tenant_id": id.TenantID, "business_session_id": id.BusinessSessionID, "runtime_session_id": id.RuntimeSessionID, "generation": id.Generation},
		"interval": map[string]any{"interval_id": interval, "interval_kind": s.intervalKind, "boundary": s.boundary},
	}
	if s.execSeq != nil {
		payload["execution_sequence"] = *s.execSeq
	}
	if s.commandID != "" {
		payload["command_id"] = s.commandID
	}
	if s.mediaID != "" {
		payload["media"] = map[string]any{"media_evidence_id": s.mediaID}
	}
	body, _ = json.Marshal(map[string]any{
		"event_id": eventID, "event_type": domain.LiveCreditEventType, "event_version": "1.0", "tenant_id": id.TenantID,
		"stream_id": id.BusinessSessionID, "ai_session_id": id.RuntimeSessionID, "request_id": "start:test", "timestamp": stamp, "payload": payload,
	})
	return eventID, body
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// emit stores a usage-evidence claim row the way the receiver does.
func (e *lcEnv) emit(id domain.LiveCreditIdentity, s evSpec, status string, signed bool) string {
	return e.emitRow(id, s, status, signed, "ai.execution.usage_evidence", "ai_runtime", time.Time{})
}

func (e *lcEnv) emitRow(id domain.LiveCreditIdentity, s evSpec, status string, signed bool, eventType, source string, received time.Time) string {
	e.t.Helper()
	eventID, body := e.envelope(id, s)
	if received.IsZero() {
		received = time.Now()
	}
	e.exec(`INSERT INTO webhook_events (source, event_id, event_type, event_version, tenant_id, stream_id, ai_session_id, request_id, signature_valid, payload_hash, raw_payload, status, received_at)
		VALUES ($1, $2, $3, '1.0', $4, $5, $6, 'start:test', $7, repeat('b', 64), $8::jsonb, $9, $10)`,
		source, eventID, eventType, id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, signed, string(body), status, received)
	return eventID
}

// emitBody stores an arbitrary (possibly forged) body as a signed claim row.
func (e *lcEnv) emitBody(tenant, eventID, body, status string, signed bool) {
	e.t.Helper()
	e.exec(`INSERT INTO webhook_events (source, event_id, event_type, tenant_id, signature_valid, payload_hash, raw_payload, status)
		VALUES ('ai_runtime', $1, 'ai.execution.usage_evidence', $2, $3, repeat('b', 64), $4::jsonb, $5)`, eventID, tenant, signed, body, status)
}

func (e *lcEnv) grant(tenant string, ms int64, key string) {
	e.t.Helper()
	if _, _, err := e.leases.Grant(context.Background(), tenant, ms, "test:anh", "018 test grant", key); err != nil {
		e.t.Fatal(err)
	}
}

type ledgerRow struct {
	Kind, Direction, Reason string
	AmountMS                int64
}

func (e *lcEnv) ledger(id domain.LiveCreditIdentity) []ledgerRow {
	e.t.Helper()
	rows, err := e.admin.Query(context.Background(), `
SELECT entry_kind, direction, reason_code, amount_ms FROM live_credit_ledger_entries
 WHERE tenant_id = $1 AND business_session_id = $2 AND generation = $3 ORDER BY created_at, id`, id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []ledgerRow
	for rows.Next() {
		var r ledgerRow
		if err := rows.Scan(&r.Kind, &r.Direction, &r.Reason, &r.AmountMS); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// net is debits minus credits of the session's entries.
func net(rows []ledgerRow) int64 {
	var total int64
	for _, r := range rows {
		if r.Direction == "debit" {
			total += r.AmountMS
		} else {
			total -= r.AmountMS
		}
	}
	return total
}

func (e *lcEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *lcEnv) intakeStatus(id domain.LiveCreditIdentity) map[string]int {
	e.t.Helper()
	rows, err := e.admin.Query(context.Background(), `SELECT status, count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 GROUP BY status`, id.TenantID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			e.t.Fatal(err)
		}
		out[s] = n
	}
	return out
}

func (e *lcEnv) mediaFor(s lcSession, firstSec int, id string) {
	e.media.set(s.LiveCreditIdentity, &domain.LiveCreditMedia{MediaEvidenceID: id, FirstBroadcastAt: e.at(firstSec)})
}

func (e *lcEnv) resetLiveCreditTables() {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		e.t.Fatal(err)
	}
	for _, table := range []string{"live_credit_lot_allocation_segments", "live_credit_lot_allocations", "live_credit_lot_sessions", "live_credit_lots", "live_credit_lot_accounts", "live_credit_leases", "live_credit_session_meters", "live_credit_ledger_entries", "live_credit_evidence_intake", "live_credit_health_observations", "live_credit_evidence_retry"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table); err != nil {
			e.t.Fatalf("%s: %v", table, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
}
