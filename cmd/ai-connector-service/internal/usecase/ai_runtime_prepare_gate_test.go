package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type countingRepo struct {
	*memoryRuntimeControlRepo
	n int
}

func (r countingRepo) CountUnbroadcastPrepares(context.Context, string, string, time.Time, time.Time) (int, error) {
	return r.n, nil
}

type stubPrepareGate struct{ err error }

func (g stubPrepareGate) CanPrepare(context.Context, string) error { return g.err }

func prepareFixture() *memoryRuntimeControlRepo {
	return &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing"},
		avatars: map[string]*domain.AIRuntimeAvatar{"host-1": {ID: "a", AIHostID: "host-1", RuntimeAvatarID: "p", Status: domain.AIRuntimeAvatarStatusReady}},
	}
}

func TestPrepareRefusedWithoutBalanceOrOverDailyCapStartsNoProvider(t *testing.T) {
	cases := map[string]struct {
		n    int
		gate PrepareCreditGate
		max  int
		want error
	}{
		"no balance":  {gate: stubPrepareGate{domain.ErrEntitlementExhausted}, max: 3, want: domain.ErrEntitlementExhausted},
		"cap reached": {n: 3, max: 3, want: domain.ErrPrepareLimit},
		"cap off":     {n: 99, max: 0, want: nil},
		"under cap":   {n: 2, gate: stubPrepareGate{}, max: 3, want: nil},
	}
	for name, c := range cases {
		repo := prepareFixture()
		provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
		control := NewAIRuntimeControlUsecase(countingRepo{repo, c.n}, repo, provider, AIRuntimeControlOptions{PrepareGate: c.gate, MaxUnbroadcastPrepares: c.max})
		_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "u", "k", domain.StartAIRuntimeSessionRequest{})
		if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
		if (c.want != nil) != (provider.starts == 0) {
			t.Errorf("%s: provider starts = %d", name, provider.starts)
		}
	}
}

func TestHTTPLiveCreditClientCanPrepareMapsGoLiveCheck(t *testing.T) {
	for body, want := range map[string]error{
		`{"success":true,"data":{"eligible":true}}`:  nil,
		`{"success":true,"data":{"eligible":false}}`: domain.ErrEntitlementExhausted,
		`{"success":true,"data":{}}`:                 domain.ErrLiveCreditUnavailable,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Livento-Internal-Secret") != "s" || r.URL.Path != "/internal/v1/live-credits/tenants/t1/go-live-check" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		err := NewHTTPLiveCreditClient(srv.URL, "s", 0).CanPrepare(context.Background(), "t1")
		srv.Close()
		if !errors.Is(err, want) || (want == nil && err != nil) {
			t.Errorf("%s: err = %v, want %v", body, err, want)
		}
	}
}

func TestVietnamDayStartSplitsDaysAtVietnamMidnight(t *testing.T) {
	at := func(h, m int, day int) time.Time { return time.Date(2026, 11, day, h, m, 0, 0, vietnamZone).UTC() }
	if !vietnamDayStart(at(23, 30, 7)).Equal(time.Date(2026, 11, 7, 0, 0, 0, 0, vietnamZone)) ||
		!vietnamDayStart(at(0, 30, 8)).Equal(time.Date(2026, 11, 8, 0, 0, 0, 0, vietnamZone)) {
		t.Fatal("23:30 and 00:30 VN must fall on different days")
	}
}

type toggleGate struct{ err error }

func (g *toggleGate) CanPrepare(context.Context, string) error { return g.err }

func TestDeniedPrepareWritesNothingAndSameKeySucceedsOnceEligible(t *testing.T) {
	repo := prepareFixture()
	gate := &toggleGate{err: domain.ErrEntitlementExhausted}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{PrepareGate: gate})
	start := func() error {
		_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "u", "same-key", domain.StartAIRuntimeSessionRequest{})
		return err
	}
	if err := start(); !errors.Is(err, domain.ErrEntitlementExhausted) || repo.session != nil {
		t.Fatalf("denial must write no row: err=%v session=%v", err, repo.session)
	}
	gate.err = nil
	if err := start(); err != nil || provider.starts != 1 {
		t.Fatalf("retry after top-up: err=%v starts=%d", err, provider.starts)
	}
}

func TestRestartOfAFailedStartIsGatedBeforeItIsWritten(t *testing.T) {
	repo := prepareFixture()
	gate := &toggleGate{}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil), failAt: 1}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{PrepareGate: gate})
	start := func() error {
		_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "u", "k", domain.StartAIRuntimeSessionRequest{})
		return err
	}
	if err := start(); err == nil || repo.session == nil || repo.session.Status != domain.AIRuntimeSessionStatusFailed {
		t.Fatalf("first attempt must fail the start: err=%v", err)
	}
	starts := provider.starts
	gate.err = domain.ErrEntitlementExhausted
	if err := start(); !errors.Is(err, domain.ErrEntitlementExhausted) || provider.starts != starts || repo.session.Status != domain.AIRuntimeSessionStatusFailed {
		t.Fatalf("denied restart must not start a provider nor leave FAILED: err=%v status=%s", err, repo.session.Status)
	}
	gate.err = nil
	if err := start(); err != nil {
		t.Fatalf("restart once eligible: %v", err)
	}
}

// claimCountingRepo makes every claim visible to the count, and widens the check-then-claim window.
type claimCountingRepo struct {
	*memoryRuntimeControlRepo
	mu     sync.Mutex
	claims int
}

func (r *claimCountingRepo) GetStreamBinding(_ context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	b := *r.binding
	b.StreamSessionID = streamSessionID
	return &b, nil
}

func (r *claimCountingRepo) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	return nil, domain.ErrAIRuntimeSessionNotFound
}

func (r *claimCountingRepo) ClaimRuntimeSession(_ context.Context, c *domain.AIRuntimeSession) (*domain.AIRuntimeSessionClaim, error) {
	r.mu.Lock()
	r.claims++
	r.mu.Unlock()
	s := *c
	s.ID = "m"
	return &domain.AIRuntimeSessionClaim{Session: &s, Acquired: true}, nil
}

func (r *claimCountingRepo) CompleteRuntimeSessionStart(_ context.Context, _, _ string, c domain.AIRuntimeSessionStartCompletion) (*domain.AIRuntimeSession, error) {
	return &domain.AIRuntimeSession{ID: "m", Status: domain.AIRuntimeSessionStatusActive, RuntimeSessionID: c.RuntimeSessionID}, nil
}

func (r *claimCountingRepo) MergeRuntimeSessionMetadata(context.Context, string, string, map[string]any) (*domain.AIRuntimeSession, error) {
	return &domain.AIRuntimeSession{ID: "m", Status: domain.AIRuntimeSessionStatusActive}, nil
}

func (r *claimCountingRepo) CountUnbroadcastPrepares(context.Context, string, string, time.Time, time.Time) (int, error) {
	r.mu.Lock()
	n := r.claims
	r.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	return n, nil
}

func TestConcurrentPreparesCannotExceedTheDailyCap(t *testing.T) {
	repo := &claimCountingRepo{memoryRuntimeControlRepo: prepareFixture()}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{MaxUnbroadcastPrepares: 2})
	var wg sync.WaitGroup
	var limited atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := control.StartSession(context.Background(), "tenant-1", fmt.Sprintf("stream-%d", i), "u", fmt.Sprintf("k%d", i), domain.StartAIRuntimeSessionRequest{})
			if errors.Is(err, domain.ErrPrepareLimit) {
				limited.Add(1)
			} else if err != nil {
				t.Errorf("an allowed prepare must complete: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if repo.claims != 2 || limited.Load() != 4 {
		t.Fatalf("claims=%d limited=%d, want 2 and 4", repo.claims, limited.Load())
	}
}
