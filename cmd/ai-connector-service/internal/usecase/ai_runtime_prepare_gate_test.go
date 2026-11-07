package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type countingRepo struct {
	*memoryRuntimeControlRepo
	n int
}

func (r countingRepo) CountUnbroadcastPrepares(context.Context, string, string, time.Time) (int, error) {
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
