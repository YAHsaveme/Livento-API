package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type rateLimitStoreStub struct {
	decision   RateLimitDecision
	err        error
	identities []string
}

func (s *rateLimitStoreStub) Take(_ context.Context, identity string, _ int64, _ time.Duration) (RateLimitDecision, error) {
	s.identities = append(s.identities, identity)
	return s.decision, s.err
}

func TestRedisRateLimitStoreSharesAnAtomicWindow(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewRedisRateLimitStore(client, "test:ratelimit")

	for attempt := 1; attempt <= 3; attempt++ {
		decision, err := store.Take(context.Background(), "tenant-user:tenant-1:user-1", 2, time.Minute)
		if err != nil {
			t.Fatalf("attempt %d: Take() error = %v", attempt, err)
		}
		wantAllowed := attempt <= 2
		if decision.Allowed != wantAllowed {
			t.Errorf("attempt %d: Allowed = %v, want %v", attempt, decision.Allowed, wantAllowed)
		}
		if decision.RetryAfter <= 0 || decision.RetryAfter > time.Minute {
			t.Errorf("attempt %d: RetryAfter = %v, want (0, 1m]", attempt, decision.RetryAfter)
		}
	}

	keys := server.Keys()
	if len(keys) != 1 || strings.Contains(keys[0], "tenant-1") || strings.Contains(keys[0], "user-1") {
		t.Fatalf("Redis keys must contain one hashed identity only, got %v", keys)
	}
}

func TestRedisRateLimitStoreIsAtomicAcrossConcurrentCallers(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewRedisRateLimitStore(client, "test:concurrent")

	const (
		callers = 64
		limit   = 17
	)
	var allowed atomic.Int64
	errorsFound := make(chan error, callers)
	var wait sync.WaitGroup
	wait.Add(callers)
	for range callers {
		go func() {
			defer wait.Done()
			decision, err := store.Take(context.Background(), "shared-client", limit, time.Minute)
			if err != nil {
				errorsFound <- err
				return
			}
			if decision.Allowed {
				allowed.Add(1)
			}
		}()
	}
	wait.Wait()
	close(errorsFound)
	for err := range errorsFound {
		t.Fatalf("concurrent Take() error = %v", err)
	}
	if got := allowed.Load(); got != limit {
		t.Fatalf("allowed callers = %d, want %d", got, limit)
	}
}

func TestSharedRateLimitPrefersAuthenticatedIdentityAndReturnsStandardHeaders(t *testing.T) {
	store := &rateLimitStoreStub{decision: RateLimitDecision{
		Allowed: true, Limit: 20, Remaining: 19, RetryAfter: time.Minute,
	}}
	handler := SharedRateLimit(SharedRateLimitOptions{
		Store: store, Limit: 20, Window: time.Minute, Scope: "studio",
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.10:443"
	ctx := context.WithValue(request.Context(), UserIDKey, "user-1")
	ctx = context.WithValue(ctx, TenantIDKey, "tenant-1")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request.WithContext(ctx))

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	if len(store.identities) != 1 || store.identities[0] != "studio\x00tenant-user:tenant-1:user-1" {
		t.Fatalf("rate limit identity = %v", store.identities)
	}
	if recorder.Header().Get("RateLimit-Limit") != "20" || recorder.Header().Get("RateLimit-Remaining") != "19" {
		t.Fatalf("rate limit headers = %v", recorder.Header())
	}
}

func TestSharedRateLimitIgnoresUnverifiedBearerBeforeRouteAuthentication(t *testing.T) {
	store := &rateLimitStoreStub{decision: RateLimitDecision{Allowed: true, Limit: 1}}
	handler := SharedRateLimit(SharedRateLimitOptions{Store: store, Limit: 1})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.19:443"
	request.Header.Set("Authorization", "Bearer super-secret-token")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if len(store.identities) != 1 || store.identities[0] != "global\x00anonymous:203.0.113.19" {
		t.Fatalf("rate limit identity = %v", store.identities)
	}
	if strings.Contains(store.identities[0], "super-secret-token") {
		t.Fatal("rate limit identity must never contain bearer token bytes")
	}
}

func TestSharedRateLimitBypassesOperationalEndpoints(t *testing.T) {
	store := &rateLimitStoreStub{err: errors.New("redis unavailable")}
	handler := SharedRateLimit(SharedRateLimitOptions{
		Store: store, Limit: 10, FailClosed: true,
		ExcludedPaths: []string{"/healthz", "/readyz", "/metrics"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNoContent {
			t.Errorf("%s status = %d, want %d", path, recorder.Code, http.StatusNoContent)
		}
	}
	if len(store.identities) != 0 {
		t.Fatalf("operational endpoints must not call the quota store: %v", store.identities)
	}
}

func TestSharedRateLimitFailsClosedInProductionMode(t *testing.T) {
	store := &rateLimitStoreStub{err: errors.New("redis unavailable")}
	nextCalls := 0
	handler := SharedRateLimit(SharedRateLimitOptions{
		Store: store, Limit: 10, FailClosed: true,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalls++
		w.WriteHeader(http.StatusNoContent)
	}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusServiceUnavailable || nextCalls != 0 {
		t.Fatalf("status = %d, next calls = %d", recorder.Code, nextCalls)
	}
	if !strings.Contains(recorder.Body.String(), "RATE_LIMIT_STORE_UNAVAILABLE") {
		t.Fatalf("response body = %s", recorder.Body.String())
	}
}

func TestSharedRateLimitReturns429WithRetryAfter(t *testing.T) {
	store := &rateLimitStoreStub{decision: RateLimitDecision{
		Allowed: false, Limit: 2, Remaining: 0, RetryAfter: 1500 * time.Millisecond,
	}}
	handler := SharedRateLimit(SharedRateLimitOptions{Store: store, Limit: 2})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusTooManyRequests)
	}
	if recorder.Header().Get("Retry-After") != "2" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", recorder.Header())
	}
	if recorder.Header().Get("RateLimit-Reset") != "2" {
		t.Fatalf("RateLimit-Reset = %q, want delay-seconds 2", recorder.Header().Get("RateLimit-Reset"))
	}
}
