package usecase

// P0-FB-013 negative-test map: "HTTP timeout after possible acceptance;
// duplicate active action -> no duplicate AI action despite ambiguous transport
// outcome". Unlike the fake-error cases in live_chat_input_delivery_test.go,
// these drive the real HTTPAIRuntimeClient against a real httptest server that
// receives the request and then does not answer before the client timeout.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/pkg/eventbus"
)

type seenRequest struct {
	IdempotencyKey string
	RequestID      string
	EventID        string
}

// ambiguousRuntime stands in for the Runtime events route. Every request is
// recorded the moment it is received. The first answerFrom-1 requests are then
// never answered (the response is "lost"); later ones get a normal routed
// outcome.
type ambiguousRuntime struct {
	server     *httptest.Server
	answerFrom int

	mu   sync.Mutex
	seen []seenRequest
}

func newAmbiguousRuntime(t *testing.T, answerFrom int) *ambiguousRuntime {
	t.Helper()
	rt := &ambiguousRuntime{answerFrom: answerFrom}
	done := make(chan struct{})
	rt.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Events []struct {
				EventID string `json:"event_id"`
			} `json:"events"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Events) != 1 {
			t.Errorf("runtime received an unreadable events request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		eventID := body.Events[0].EventID
		rt.mu.Lock()
		rt.seen = append(rt.seen, seenRequest{
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
			RequestID:      r.Header.Get("X-Request-ID"),
			EventID:        eventID,
		})
		n := len(rt.seen)
		rt.mu.Unlock()

		if n < rt.answerFrom {
			select { // accepted-or-not is unknowable to the client: no response, ever
			case <-r.Context().Done():
			case <-done:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":1,"events":[{"event_id":"` + eventID + `","status":"routed"}]}`))
	}))
	t.Cleanup(func() { close(done); rt.server.Close() })
	return rt
}

func (rt *ambiguousRuntime) requests() []seenRequest {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]seenRequest(nil), rt.seen...)
}

// countingStore wraps a real or in-memory AIRequestRepository and counts what
// the usecase actually did to the durable identity.
type countingStore struct {
	inner domain.AIRequestRepository

	mu                                       sync.Mutex
	claims, acquired, completes, fails, rels int
	lastFailStatus                           domain.AIRequestStatus
}

func (s *countingStore) ClaimAIRequest(ctx context.Context, rec *domain.AIRequestRecord, until time.Time) (*domain.AIRequestClaim, error) {
	claim, err := s.inner.ClaimAIRequest(ctx, rec, until)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims++
	if err == nil && claim != nil && claim.Acquired {
		s.acquired++
	}
	return claim, err
}

func (s *countingStore) CompleteAIRequest(ctx context.Context, tenant, key string, attempt int, p domain.AIRequestCompletion) (*domain.AIRequestRecord, error) {
	s.mu.Lock()
	s.completes++
	s.mu.Unlock()
	return s.inner.CompleteAIRequest(ctx, tenant, key, attempt, p)
}

func (s *countingStore) FailAIRequest(ctx context.Context, tenant, key string, attempt int, p domain.AIRequestFailure) (*domain.AIRequestRecord, error) {
	s.mu.Lock()
	s.fails++
	s.lastFailStatus = p.Status
	s.mu.Unlock()
	return s.inner.FailAIRequest(ctx, tenant, key, attempt, p)
}

func (s *countingStore) ReleaseAIRequestClaim(ctx context.Context, tenant, key string, attempt int, at time.Time) (*domain.AIRequestRecord, error) {
	s.mu.Lock()
	s.rels++
	s.mu.Unlock()
	return s.inner.ReleaseAIRequestClaim(ctx, tenant, key, attempt, at)
}

// memAIRequestStore is a small stateful stand-in with the claim semantics the
// Postgres repository has: one row per identity, terminal rows and live locks
// are duplicates, writes are fenced by attempt number.
type memAIRequestStore struct {
	mu  sync.Mutex
	rec *domain.AIRequestRecord
}

func (m *memAIRequestStore) ClaimAIRequest(_ context.Context, rec *domain.AIRequestRecord, until time.Time) (*domain.AIRequestClaim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec == nil {
		c := *rec
		c.AttemptCount = 1
		c.LockedUntil = &until
		m.rec = &c
		out := c
		return &domain.AIRequestClaim{Record: &out, Acquired: true}, nil
	}
	out := *m.rec
	if m.rec.Status == domain.AIRequestStatusProcessing {
		if m.rec.LockedUntil == nil || !m.rec.LockedUntil.After(time.Now()) {
			m.rec.AttemptCount++
			m.rec.LockedUntil = &until
			out = *m.rec
			return &domain.AIRequestClaim{Record: &out, Acquired: true, Duplicate: true}, nil
		}
	}
	return &domain.AIRequestClaim{Record: &out, Duplicate: true}, nil
}

func (m *memAIRequestStore) close(attempt int, status domain.AIRequestStatus) (*domain.AIRequestRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec == nil || m.rec.Status != domain.AIRequestStatusProcessing || m.rec.AttemptCount != attempt {
		return nil, domain.ErrAIRequestStaleClaim
	}
	m.rec.Status = status
	out := *m.rec
	return &out, nil
}

func (m *memAIRequestStore) CompleteAIRequest(_ context.Context, _, _ string, attempt int, _ domain.AIRequestCompletion) (*domain.AIRequestRecord, error) {
	return m.close(attempt, domain.AIRequestStatusCompleted)
}

func (m *memAIRequestStore) FailAIRequest(_ context.Context, _, _ string, attempt int, p domain.AIRequestFailure) (*domain.AIRequestRecord, error) {
	status := p.Status
	if status == "" {
		status = domain.AIRequestStatusFailed
	}
	return m.close(attempt, status)
}

func (m *memAIRequestStore) ReleaseAIRequestClaim(_ context.Context, _, _ string, attempt int, _ time.Time) (*domain.AIRequestRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec != nil && m.rec.Status == domain.AIRequestStatusProcessing && m.rec.AttemptCount == attempt {
		m.rec.LockedUntil = nil
	}
	return m.rec, nil
}

// timeoutBackend is one durable store plus a way to read the identity back.
type timeoutBackend struct {
	store    domain.AIRequestRepository
	tenantID string
	// state returns the status of the identity and how many rows exist for it.
	state func(t *testing.T, key string) (string, int)
}

func memoryTimeoutBackend(*testing.T) timeoutBackend {
	m := &memAIRequestStore{}
	return timeoutBackend{
		store:    m,
		tenantID: uuid.NewString(),
		state: func(_ *testing.T, _ string) (string, int) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.rec == nil {
				return "", 0
			}
			return string(m.rec.Status), 1
		},
	}
}

func postgresTimeoutBackend(t *testing.T) timeoutBackend {
	t.Helper()
	raw := os.Getenv("LIVENTO_AI_REQUEST_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_AI_REQUEST_TEST_DATABASE_URL for the Postgres-backed variant")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_ai_request_test" {
		t.Fatal("AI request integration tests require a loopback livento_ai_request_test database")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "ai_request_http_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(c, "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, name := range []string{
		"000001_core_auth_tenant.up.sql",
		"000011_ai_request_idempotency.up.sql",
		"000044_ai_request_non_deliverable_status.up.sql",
	} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		// CREATE EXTENSION races with the repository package suite, which runs
		// in a parallel test binary against the same database. The multi-statement
		// Exec is one implicit transaction, so a lost race rolled back cleanly.
		var execErr error
		for try := 0; try < 10; try++ {
			if _, execErr = pool.Exec(ctx, string(sql)); execErr == nil || !strings.Contains(execErr.Error(), "pg_extension_name_index") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if execErr != nil {
			t.Fatalf("apply %s: %v", name, execErr)
		}
	}
	tenantID, ownerID := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, "INSERT INTO users(id, email, password_hash) VALUES($1,$2,'fixture-hash')", ownerID, ownerID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO tenants(id, name, slug, created_by) VALUES($1,$2,$3,$4)", tenantID, "Timeout Tenant", "to-"+strings.ReplaceAll(tenantID, "-", ""), ownerID); err != nil {
		t.Fatal(err)
	}
	return timeoutBackend{
		store:    repository.NewPostgresAIRequestRepository(pool),
		tenantID: tenantID,
		state: func(t *testing.T, key string) (string, int) {
			t.Helper()
			var n int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM ai_requests WHERE tenant_id=$1 AND idempotency_key=$2", tenantID, key).Scan(&n); err != nil {
				t.Fatal(err)
			}
			var status string
			if n > 0 {
				if err := pool.QueryRow(ctx, "SELECT status FROM ai_requests WHERE tenant_id=$1 AND idempotency_key=$2", tenantID, key).Scan(&status); err != nil {
					t.Fatal(err)
				}
			}
			return status, n
		},
	}
}

func realHTTPTimeoutEvent(tenantID string, now time.Time) eventbus.Event {
	e := deliveryEvent(now)
	e.TenantID = tenantID
	e.Payload.(map[string]any)["tenant_id"] = tenantID
	return e
}

// realHTTPTimeoutUsecase wires the real HTTP client the way main.go does
// (NewHTTPAIRuntimeClientWithOptions with a Timeout, usecase RequestTimeout
// above it), with a short timeout so the "no answer" window is real but fast.
func realHTTPTimeoutUsecase(rt *ambiguousRuntime, store domain.AIRequestRepository, now time.Time) *LiveChatInputUsecase {
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{
		BaseURL: rt.server.URL,
		Timeout: 150 * time.Millisecond,
	})
	return NewLiveChatInputUsecase(client, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-1",
		IdempotencyStore:   store,
		RetryBackoffs:      []time.Duration{time.Millisecond, time.Millisecond},
		RequestTimeout:     5 * time.Second,
		// Real clock: the claim lock is compared against wall time, so a frozen
		// clock would make every lock look already expired.
	})
}

func forEachTimeoutBackend(t *testing.T, run func(t *testing.T, b timeoutBackend)) {
	t.Run("memory", func(t *testing.T) { run(t, memoryTimeoutBackend(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, postgresTimeoutBackend(t)) })
}

func assertSameIdentityOnEveryAttempt(t *testing.T, reqs []seenRequest, wantKey string) {
	t.Helper()
	for i, r := range reqs {
		if r.IdempotencyKey == "" || r.IdempotencyKey != wantKey {
			t.Fatalf("attempt %d Idempotency-Key = %q, want %q on every attempt so the Runtime can deduplicate", i+1, r.IdempotencyKey, wantKey)
		}
		if r.EventID == "" || r.EventID != reqs[0].EventID || r.RequestID != reqs[0].RequestID {
			t.Fatalf("attempt %d changed event/request identity: %+v vs %+v", i+1, r, reqs[0])
		}
	}
}

// The client itself must report an unanswered request as a transport failure,
// never as a delivered outcome.
func TestRealHTTPUnansweredRequestIsTransportAmbiguousNeverDelivered(t *testing.T) {
	rt := newAmbiguousRuntime(t, 100)
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: rt.server.URL, Timeout: 150 * time.Millisecond})

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("SubmitLiveInput() error = %v, want ErrAIRuntimeUnavailable (retryable, ambiguous)", err)
	}
	if resp.Status != "" {
		t.Fatalf("status = %q, want no outcome from an unanswered request", resp.Status)
	}
	if got := len(rt.requests()); got != 1 {
		t.Fatalf("runtime received %d requests, want 1 (it received it, then never answered)", got)
	}
}

// Every attempt hangs: the bounded budget is spent on the same identity and the
// result is the audited non_deliverable, never completed.
func TestRealHTTPTimeoutExhaustionClaimsOnceNeverCompletes(t *testing.T) {
	forEachTimeoutBackend(t, func(t *testing.T, b timeoutBackend) {
		now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
		rt := newAmbiguousRuntime(t, 100)
		store := &countingStore{inner: b.store}
		uc := realHTTPTimeoutUsecase(rt, store, now)
		event := realHTTPTimeoutEvent(b.tenantID, now)

		result, err := uc.HandleChatEvent(context.Background(), event)
		if !errors.Is(err, domain.ErrLiveChatRetryExhausted) {
			t.Fatalf("HandleChatEvent() error = %v, want explicit exhaustion", err)
		}
		if result.Status != domain.LiveChatDeliveryStatusNonDeliverable || result.Reason != "delivery_retry_exhausted" {
			t.Fatalf("result = %q/%q, want non_deliverable/delivery_retry_exhausted (not ai_runtime_session_not_found)", result.Status, result.Reason)
		}
		if result.Attempts != 3 {
			t.Fatalf("attempts = %d, want 3", result.Attempts)
		}
		reqs := rt.requests()
		if len(reqs) != 3 {
			t.Fatalf("runtime received %d requests, want one per attempt (3)", len(reqs))
		}
		assertSameIdentityOnEveryAttempt(t, reqs, result.IdempotencyKey)

		if store.acquired != 1 || store.completes != 0 || store.fails != 1 || store.lastFailStatus != domain.AIRequestStatusNonDeliverable {
			t.Fatalf("store acquired/completes/fails/failStatus = %d/%d/%d/%q, want 1/0/1/non_deliverable", store.acquired, store.completes, store.fails, store.lastFailStatus)
		}
		if status, rows := b.state(t, result.IdempotencyKey); status != string(domain.AIRequestStatusNonDeliverable) || rows != 1 {
			t.Fatalf("durable identity = %q (%d rows), want one non_deliverable row, never completed", status, rows)
		}

		// A redelivery of the exhausted identity must not start a new action.
		again, err := uc.HandleChatEvent(context.Background(), event)
		if err != nil {
			t.Fatalf("redelivery error = %v", err)
		}
		if again.Status != "duplicate" || again.Reason != "already_non_deliverable" {
			t.Fatalf("redelivery = %q/%q, want duplicate/already_non_deliverable", again.Status, again.Reason)
		}
		if got := len(rt.requests()); got != 3 {
			t.Fatalf("redelivery reached the runtime: %d requests, want still 3", got)
		}
		if store.acquired != 1 || store.completes != 0 {
			t.Fatalf("redelivery re-claimed or completed: acquired=%d completes=%d", store.acquired, store.completes)
		}
	})
}

// The first request is received but never answered; a later attempt succeeds.
// The identity is claimed once and completed exactly once.
func TestRealHTTPLateSuccessAfterTimeoutCompletesExactlyOnce(t *testing.T) {
	forEachTimeoutBackend(t, func(t *testing.T, b timeoutBackend) {
		now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
		rt := newAmbiguousRuntime(t, 2) // request 1 hangs, request 2 answers
		store := &countingStore{inner: b.store}
		uc := realHTTPTimeoutUsecase(rt, store, now)
		event := realHTTPTimeoutEvent(b.tenantID, now)

		result, err := uc.HandleChatEvent(context.Background(), event)
		if err != nil {
			t.Fatalf("HandleChatEvent() error = %v", err)
		}
		if result.Status != domain.LiveChatDeliveryStatusRouted || result.Attempts != 2 {
			t.Fatalf("result = %q after %d attempts, want routed after 2", result.Status, result.Attempts)
		}
		reqs := rt.requests()
		if len(reqs) != 2 {
			t.Fatalf("runtime received %d requests, want 2", len(reqs))
		}
		assertSameIdentityOnEveryAttempt(t, reqs, result.IdempotencyKey)
		if store.acquired != 1 || store.completes != 1 || store.fails != 0 {
			t.Fatalf("store acquired/completes/fails = %d/%d/%d, want 1/1/0", store.acquired, store.completes, store.fails)
		}
		if status, rows := b.state(t, result.IdempotencyKey); status != string(domain.AIRequestStatusCompleted) || rows != 1 {
			t.Fatalf("durable identity = %q (%d rows), want one completed row", status, rows)
		}

		again, err := uc.HandleChatEvent(context.Background(), event)
		if err != nil || again.Status != "duplicate" {
			t.Fatalf("redelivery = %v/%v, want duplicate", again, err)
		}
		if got := len(rt.requests()); got != 2 || store.completes != 1 || store.acquired != 1 {
			t.Fatalf("redelivery duplicated the action: requests=%d completes=%d acquired=%d", got, store.completes, store.acquired)
		}
	})
}

// While the first delivery sits in its unanswered window, a concurrent
// redelivery of the same identity must be a duplicate: no second claim and no
// second action of its own.
func TestRealHTTPRedeliveryDuringUnansweredWindowDoesNotDuplicate(t *testing.T) {
	forEachTimeoutBackend(t, func(t *testing.T, b timeoutBackend) {
		now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
		rt := newAmbiguousRuntime(t, 100)
		store := &countingStore{inner: b.store}
		uc := realHTTPTimeoutUsecase(rt, store, now)
		event := realHTTPTimeoutEvent(b.tenantID, now)

		first := make(chan *domain.LiveChatInputResult, 1)
		go func() {
			r, _ := uc.HandleChatEvent(context.Background(), event)
			first <- r
		}()
		deadline := time.Now().Add(5 * time.Second)
		for len(rt.requests()) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("runtime never received the first request")
			}
			time.Sleep(time.Millisecond)
		}

		dup, err := uc.HandleChatEvent(context.Background(), event)
		if err != nil || dup.Status != "duplicate" {
			t.Fatalf("concurrent redelivery = %v/%v, want duplicate", dup, err)
		}

		res := <-first
		if res.Status != domain.LiveChatDeliveryStatusNonDeliverable {
			t.Fatalf("first delivery = %q, want non_deliverable after exhaustion", res.Status)
		}
		// Only the first worker's own bounded attempts ever reached the Runtime.
		reqs := rt.requests()
		if len(reqs) != 3 {
			t.Fatalf("runtime received %d requests, want 3 (the redelivery added none)", len(reqs))
		}
		assertSameIdentityOnEveryAttempt(t, reqs, res.IdempotencyKey)
		if store.acquired != 1 || store.completes != 0 {
			t.Fatalf("acquired/completes = %d/%d, want 1/0 (second claim rejected, nothing completed)", store.acquired, store.completes)
		}
		if status, rows := b.state(t, res.IdempotencyKey); status != string(domain.AIRequestStatusNonDeliverable) || rows != 1 {
			t.Fatalf("durable identity = %q (%d rows), want one non_deliverable row", status, rows)
		}
	})
}
