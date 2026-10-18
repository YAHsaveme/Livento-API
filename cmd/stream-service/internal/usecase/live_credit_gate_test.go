package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type creditGateDouble struct {
	err   error
	calls int
}

func (c *creditGateDouble) CanGoLive(context.Context, string) error {
	c.calls++
	return c.err
}

func TestGoLiveCreditGateRefusesBeforeAnythingIsPublished(t *testing.T) {
	gate := &gateDouble{applies: true}
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), gate)
	if _, err := uc.MarkReady(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	credit := &creditGateDouble{err: domain.ErrLiveCreditInsufficient}
	uc.(*streamUsecase).options.CreditGate = credit

	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrLiveCreditInsufficient) {
		t.Fatalf("err = %v", err)
	}
	if gate.prepared != 0 || gate.faults != 0 || credit.calls != 1 {
		t.Fatalf("nothing may be published when credit is refused: prepared=%d faults=%d credit calls=%d", gate.prepared, gate.faults, credit.calls)
	}
	// unreadable balance fails closed too
	credit.err = domain.ErrLiveCreditUnavailable
	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrLiveCreditUnavailable) || gate.prepared != 0 {
		t.Fatalf("err=%v prepared=%d", err, gate.prepared)
	}
	// credit topped up: the same session goes live
	credit.err = nil
	got, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || got.Status != domain.StatusLive || gate.prepared != 1 {
		t.Fatalf("got=%+v err=%v prepared=%d", got, err, gate.prepared)
	}
	// a repeated GoLive on a LIVE session is idempotent and never asks the credit gate again
	credit.err = domain.ErrLiveCreditInsufficient
	before := credit.calls
	if again, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil || again.Status != domain.StatusLive || credit.calls != before {
		t.Fatalf("a running Live must not be touched by a later balance: err=%v calls=%d->%d", err, before, credit.calls)
	}
}

func TestUsageLiveCreditGateDecisions(t *testing.T) {
	tenant := uuid.NewString()
	serve := func(status int, body string, check func(*http.Request)) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if check != nil {
				check(r)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}
	ctx := context.Background()

	var path, secret string
	ok := serve(200, `{"balance_ms": 600000, "outstanding_lease_ms": 60000}`, func(r *http.Request) {
		path, secret = r.URL.Path, r.Header.Get("X-Livento-Internal-Secret")
	})
	defer ok.Close()
	if err := NewUsageLiveCreditGate(ok.URL, "s3cret", 180000, time.Second).CanGoLive(ctx, tenant); err != nil {
		t.Fatalf("540000 ms available must pass: %v", err)
	}
	if path != "/internal/v1/live-credits/tenants/"+tenant+"/summary" || secret != "s3cret" {
		t.Fatalf("wrong request: %q %q", path, secret)
	}

	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"balance below the floor", 200, `{"balance_ms": 100000, "outstanding_lease_ms": 0}`, domain.ErrLiveCreditInsufficient},
		{"lease eats the balance", 200, `{"balance_ms": 200000, "outstanding_lease_ms": 100000}`, domain.ErrLiveCreditInsufficient},
		{"zero balance", 200, `{"balance_ms": 0}`, domain.ErrLiveCreditInsufficient},
		{"negative balance", 200, `{"balance_ms": -5}`, domain.ErrLiveCreditInsufficient},
		{"missing balance is unavailable, never enough", 200, `{"unit":"ms"}`, domain.ErrLiveCreditUnavailable},
		{"garbage", 200, `not json`, domain.ErrLiveCreditUnavailable},
		{"usage-service error", 500, `{}`, domain.ErrLiveCreditUnavailable},
		{"unauthorized", 401, `{}`, domain.ErrLiveCreditUnavailable},
	}
	for _, tc := range cases {
		srv := serve(tc.status, tc.body, nil)
		err := NewUsageLiveCreditGate(srv.URL, "s3cret", 180000, time.Second).CanGoLive(ctx, tenant)
		srv.Close()
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	// unreachable, bad tenant id and missing configuration all fail closed
	if err := NewUsageLiveCreditGate("http://127.0.0.1:1", "s3cret", 0, 200*time.Millisecond).CanGoLive(ctx, tenant); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	if err := NewUsageLiveCreditGate(ok.URL, "s3cret", 0, time.Second).CanGoLive(ctx, "../../x"); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Errorf("bad tenant id: %v", err)
	}
	if err := NewUsageLiveCreditGate(ok.URL, "", 0, time.Second).CanGoLive(ctx, tenant); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Errorf("missing secret: %v", err)
	}
}
