package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

// FIND-1 service-level integration. Real parts: the ai-connector PostgreSQL
// runtime repository, control usecase, prepare/stop consumer handler, merchant
// preparation and HTTP stream notifier, talking to a separately running
// stream-service binary on the same disposable database. Substitutes: an
// in-process Runtime double (no Python Runtime, no media) and direct Handle
// calls in place of Kafka delivery. The broker's retry-on-error contract is
// modelled by retrying Handle until it returns nil.
type serviceEnv struct {
	t        *testing.T
	db       *pgxpool.Pool
	repo     domain.AIRuntimeSessionRepository
	runtime  *serviceRuntime
	control  domain.AIRuntimeControlUsecase
	consumer *RuntimeLifecycleConsumer
	manager  MerchantPreparationManager
	tenant   string
	host     string
	config   string
}

// serviceRuntime is a concurrency-safe Runtime double speaking the P0
// execution and bind contracts.
type serviceRuntime struct {
	*DummyAIRuntime
	mu       sync.Mutex
	starts   int
	stops    []string
	failAt   int
	identity map[string]executioncontract.Identity
}

func (r *serviceRuntime) Readiness(context.Context) (domain.AIRuntimeHealth, error) {
	return domain.AIRuntimeHealth{OK: true, Capabilities: domain.AIRuntimeCapabilities{Version: executioncontract.Version,
		Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}}}, nil
}

func (r *serviceRuntime) StartRuntimeSession(ctx context.Context, avatarID string, sandbox bool) (AIRuntimeProviderSessionStart, error) {
	return r.StartRuntimeExecution(ctx, avatarID, sandbox, executioncontract.Identity{}, false)
}

func (r *serviceRuntime) StartRuntimeExecution(_ context.Context, _ string, _ bool, identity executioncontract.Identity, _ bool) (AIRuntimeProviderSessionStart, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts++
	if r.failAt > 0 && r.starts == r.failAt {
		return AIRuntimeProviderSessionStart{}, errors.New("provider start failed")
	}
	id := "rt-" + uuid.NewString()
	identity.RuntimeSessionID = id
	r.identity[id] = identity
	return AIRuntimeProviderSessionStart{SessionID: id, LiveKitURL: "ws://livekit.test", LiveKitClientToken: "token", Mode: "SANDBOX"}, nil
}

func (r *serviceRuntime) Stop(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops = append(r.stops, id)
	return nil
}

func (r *serviceRuntime) GetExecution(_ context.Context, id string) (executioncontract.State, executioncontract.Capabilities, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return executioncontract.State{Identity: r.identity[id], Phase: executioncontract.Preparing}, executioncontract.Capabilities{Version: executioncontract.Version}, nil
}

func (r *serviceRuntime) RequestExecutionCommand(context.Context, string, executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	return executioncontract.CommandOutcome{}, false, nil
}

func (r *serviceRuntime) BindScriptSet(_ context.Context, id string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	return map[string]any{"ok": true, "session_id": id, "binding": map[string]any{"script_set_id": req.ScriptSetID,
		"products": []any{map[string]any{"product_id": "product-1", "approved_version_id": "version-1"}}}}, nil
}

func (r *serviceRuntime) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts, len(r.stops)
}

func newServiceEnv(t *testing.T) *serviceEnv {
	t.Helper()
	raw, streamURL, secret := os.Getenv("LIVENTO_FIND1_TEST_DATABASE_URL"), os.Getenv("LIVENTO_FIND1_STREAM_SERVICE_URL"), os.Getenv("LIVENTO_FIND1_STREAM_SERVICE_SECRET")
	if raw == "" || streamURL == "" || secret == "" {
		t.Skip("set LIVENTO_FIND1_TEST_DATABASE_URL, LIVENTO_FIND1_STREAM_SERVICE_URL and LIVENTO_FIND1_STREAM_SERVICE_SECRET for the FIND-1 service-level suite")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/livento_find1_test" {
		t.Fatal("FIND-1 service tests require the loopback livento_find1_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	repo := repository.NewPostgresAIRuntimeControlRepository(db)
	runtime := &serviceRuntime{DummyAIRuntime: NewDummyAIRuntime(nil), identity: map[string]executioncontract.Identity{}}
	control := NewAIRuntimeControlUsecase(repo, repo, runtime, AIRuntimeControlOptions{})
	notifier := NewHTTPStreamRuntimeNotifier(streamURL, secret, 5*time.Second)
	products := &fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}}
	e := &serviceEnv{
		t: t, db: db, repo: repo, runtime: runtime, control: control,
		consumer: NewRuntimeLifecycleConsumer(control, notifier, RuntimeLifecycleOptions{
			CatalogPreparer: NewDefaultRuntimeCatalogPreparer(products, control, RuntimeCatalogPreparerOptions{SessionRepo: repo}),
			Sessions:        repo,
		}),
		manager: NewMerchantPreparationManager(products, control, repo, serviceAuthoring{}, MerchantPreparationOptions{Readiness: notifier}),
		tenant:  uuid.NewString(), host: uuid.NewString(), config: uuid.NewString(),
	}
	owner := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@find1.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, owner)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, e.host, e.tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, e.config, e.host, e.tenant)
	return e
}

type serviceAuthoring struct{ merchantAuthoringStub }

func (serviceAuthoring) GetMerchantScriptSet(_ context.Context, id string) (map[string]any, error) {
	return map[string]any{"id": id, "merchant_scope": serviceScopes.get(id), "product_ids": []any{"product-1"}}, nil
}

// serviceScopes stands in for Runtime-owned merchant scope per script set.
var serviceScopes = &scopeRegistry{scopes: map[string]map[string]any{}}

type scopeRegistry struct {
	mu     sync.Mutex
	scopes map[string]map[string]any
}

func (s *scopeRegistry) get(id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scopes[id]
}

func (s *scopeRegistry) set(id, tenantID, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes[id] = map[string]any{"tenant_id": tenantID, "business_session_id": sessionID}
}

func (e *serviceEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("fixture %q: %v", sql, err)
	}
}

func (e *serviceEnv) preparingStream(mode string) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, 'FIND-1', 'account-1', 'preparing', now(), now() + interval '2 hours', $5)`, id, e.tenant, e.host, e.config, mode)
	return id
}

func (e *serviceEnv) streamStatus(id string) (string, string) {
	e.t.Helper()
	var status string
	var reason *string
	if err := e.db.QueryRow(e.t.Context(), `SELECT status, failure_reason FROM stream_sessions WHERE id = $1`, id).Scan(&status, &reason); err != nil {
		e.t.Fatal(err)
	}
	if reason == nil {
		return status, ""
	}
	return status, *reason
}

func (e *serviceEnv) runtimeRows(id string) (int, string) {
	e.t.Helper()
	var count int
	var status string
	if err := e.db.QueryRow(e.t.Context(), `SELECT count(*), COALESCE(max(status), '') FROM ai_runtime_sessions WHERE stream_session_id = $1`, id).Scan(&count, &status); err != nil {
		e.t.Fatal(err)
	}
	return count, status
}

// deliver models at-least-once broker delivery with retry on handler error.
func (e *serviceEnv) deliver(event eventbus.Event) {
	e.t.Helper()
	var err error
	for attempt := 0; attempt < 50; attempt++ {
		if err = e.consumer.Handle(e.t.Context(), event); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("event %s never acknowledged: %v", event.EventType, err)
}

func (e *serviceEnv) event(kind, id, stream string) eventbus.Event {
	return eventbus.Event{EventID: id, EventType: kind, TenantID: e.tenant, SessionID: stream}
}

func (e *serviceEnv) bind(stream string) error {
	setID := "set-" + stream
	serviceScopes.set(setID, e.tenant, stream)
	if err := e.repo.(domain.ScriptPreparationStore).MergeScriptPreparation(e.t.Context(), e.tenant, stream, map[string]any{"merchant_preparation": map[string]any{"script_set_id": setID}}); err != nil {
		return err
	}
	_, err := e.manager.Bind(e.t.Context(), e.tenant, stream)
	return err
}

func TestFIND1ServiceP0PreparationBindingReachesReady(t *testing.T) {
	e := newServiceEnv(t)
	stream := e.preparingStream(domain.CatalogPreparationModeMerchantPreparationRequired)
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-1", stream))
	if status, _ := e.streamStatus(stream); status != "preparing" {
		t.Fatalf("unbound P0 stream status = %s, want preparing", status)
	}
	if count, status := e.runtimeRows(stream); count != 1 || status != "active" {
		t.Fatalf("runtime rows = %d %s", count, status)
	}
	if err := e.bind(stream); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if status, _ := e.streamStatus(stream); status != "ready" {
		t.Fatalf("bound P0 stream status = %s, want ready", status)
	}
	var generation, runtimeID string
	if err := e.db.QueryRow(t.Context(), `SELECT id::text, metadata->'merchant_binding'->>'generation' FROM ai_runtime_sessions WHERE stream_session_id = $1`, stream).Scan(&runtimeID, &generation); err != nil || generation != runtimeID {
		t.Fatalf("binding evidence generation %q for runtime %q: %v", generation, runtimeID, err)
	}
	var recorded string
	if err := e.db.QueryRow(t.Context(), `SELECT metadata->>'runtime_generation' FROM stream_session_status_events WHERE session_id = $1 AND to_status = 'ready'`, stream).Scan(&recorded); err != nil || recorded != runtimeID {
		t.Fatalf("READY event generation %q: %v", recorded, err)
	}
	// Late and duplicate events after READY: no second runtime, no failure.
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-1", stream))
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-late", stream))
	if starts, _ := e.runtime.counts(); starts != 1 {
		t.Fatalf("provider starts = %d", starts)
	}
	if status, _ := e.streamStatus(stream); status != "ready" {
		t.Fatalf("status after late events = %s", status)
	}
	// Stale generation callbacks cannot move the READY session.
	notifier := NewHTTPStreamRuntimeNotifier(os.Getenv("LIVENTO_FIND1_STREAM_SERVICE_URL"), os.Getenv("LIVENTO_FIND1_STREAM_SERVICE_SECRET"), 5*time.Second)
	if err := notifier.MarkRuntimeFailed(t.Context(), StreamRuntimeFailedNotification{TenantID: e.tenant, StreamSessionID: stream, Reason: "stale", Generation: uuid.NewString()}); !errors.Is(err, ErrStreamCallbackRejected) {
		t.Fatalf("stale failure callback: %v", err)
	}
	if err := notifier.MarkRuntimeFailed(t.Context(), StreamRuntimeFailedNotification{TenantID: e.tenant, StreamSessionID: stream, Reason: "no generation"}); !errors.Is(err, ErrStreamCallbackRejected) {
		t.Fatalf("generation-less failure against active runtime: %v", err)
	}
	if status, _ := e.streamStatus(stream); status != "ready" {
		t.Fatalf("stale callbacks changed status to %s", status)
	}
}

func TestFIND1ServiceConcurrentStartsHaveOneAuthoritativeRuntime(t *testing.T) {
	e := newServiceEnv(t)
	stream := e.preparingStream(domain.CatalogPreparationModeMerchantPreparationRequired)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.deliver(e.event(TopicStreamPrepareRequested, fmt.Sprintf("prepare-%d", i), stream))
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		// Studio's own start races the broker; it may lose with a conflict.
		_, _ = e.control.StartSession(t.Context(), e.tenant, stream, "owner", "studio-key", domain.StartAIRuntimeSessionRequest{})
	}()
	wg.Wait()
	if count, status := e.runtimeRows(stream); count != 1 || status != "active" {
		t.Fatalf("runtime rows = %d %s", count, status)
	}
	if starts, stops := e.runtime.counts(); starts != 1 || stops != 0 {
		t.Fatalf("provider starts=%d stops=%d, want one runtime", starts, stops)
	}
	if status, _ := e.streamStatus(stream); status != "preparing" {
		t.Fatalf("status = %s, want preparing", status)
	}
}

func TestFIND1ServicePartialStartFailureLeavesNoOrphan(t *testing.T) {
	e := newServiceEnv(t)
	stream := e.preparingStream(domain.CatalogPreparationModeMerchantPreparationRequired)
	secondHost, secondConfig := uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host-2')`, secondHost, e.tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, secondConfig, secondHost, e.tenant)
	e.exec(`INSERT INTO stream_session_cast_members (id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id, role, position)
		VALUES (gen_random_uuid(), $1, $2, $3, $4, 'primary', 0), (gen_random_uuid(), $1, $2, $5, $6, 'cohost', 1)`, e.tenant, stream, e.host, e.config, secondHost, secondConfig)
	e.exec(`INSERT INTO ai_runtime_avatars (tenant_id, ai_host_id, ai_host_config_id, runtime_avatar_id, status)
		VALUES ($1, $2, $3, $4, 'ready'), ($1, $5, $6, $7, 'ready')`, e.tenant, e.host, e.config, "avatar-"+e.host, secondHost, secondConfig, "avatar-"+secondHost)
	e.runtime.failAt = 2
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-1", stream))
	if starts, stops := e.runtime.counts(); starts != 2 || stops != 1 {
		t.Fatalf("partial cast start not compensated: starts=%d stops=%d", starts, stops)
	}
	if _, status := e.runtimeRows(stream); status != "failed" {
		t.Fatalf("runtime row status = %s", status)
	}
	if status, _ := e.streamStatus(stream); status != "failed" {
		t.Fatalf("stream status = %s, want truthful failure", status)
	}
}

func TestFIND1ServiceLegacyPreparationUnchanged(t *testing.T) {
	e := newServiceEnv(t)
	stream := e.preparingStream(domain.CatalogPreparationModeLegacy)
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-1", stream))
	if status, _ := e.streamStatus(stream); status != "ready" {
		t.Fatalf("legacy stream status = %s, want ready", status)
	}
}

// Requires a stream-service started with a short STREAM_PREPARATION_TIMEOUT;
// run alone (see the FIND-1 evidence runner) because the scheduler fails every
// preparing stream in the database once it times out.
func TestFIND1ServiceMissingBindingTimesOutAndCleansUpRuntime(t *testing.T) {
	if os.Getenv("LIVENTO_FIND1_TIMEOUT_SCENARIO") == "" {
		t.Skip("set LIVENTO_FIND1_TIMEOUT_SCENARIO with a short-timeout stream-service")
	}
	e := newServiceEnv(t)
	stream := e.preparingStream(domain.CatalogPreparationModeMerchantPreparationRequired)
	e.deliver(e.event(TopicStreamPrepareRequested, "prepare-1", stream))
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, reason := e.streamStatus(stream)
		if status == "failed" {
			if reason != "preparation_timeout" {
				t.Fatalf("failure reason = %q", reason)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream never timed out: %s", status)
		}
		time.Sleep(250 * time.Millisecond)
	}
	e.deliver(e.event(TopicStreamFailed, "failed-1", stream))
	if _, status := e.runtimeRows(stream); status != "stopped" {
		t.Fatalf("runtime after timeout = %s, want stopped", status)
	}
	if _, stops := e.runtime.counts(); stops != 1 {
		t.Fatalf("provider stops = %d", stops)
	}
	if err := e.bind(stream); err == nil {
		t.Fatal("bind after timeout succeeded")
	}
	if status, _ := e.streamStatus(stream); status != "failed" {
		t.Fatalf("late bind changed status to %s", status)
	}
}
