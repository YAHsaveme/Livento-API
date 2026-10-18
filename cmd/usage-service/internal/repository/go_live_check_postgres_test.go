package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// noMedia is the media source of a tenant with no open session: it is never asked.
type noMedia struct{}

func (noMedia) MediaEvidence(context.Context, domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	return nil, nil
}

// Real-Postgres proof of the go-live pre-check: it uses the lease availability computation and the closing reserve
// (120000 ms) plus the smallest first lease the runtime accepts (15000 ms) as its threshold, to the millisecond.
func TestPostgresGoLiveCheckMatchesTheLeaseAvailability(t *testing.T) {
	e := newNoticeEnv(t, "")
	store := NewPostgresLiveCreditRepository(e.pool)
	cfg := usecase.LiveCreditConfig{}
	now := func() time.Time { return time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC) }
	settlement := usecase.NewLiveCreditSettlement(store, noMedia{}, cfg, now)
	leases := usecase.NewLiveCreditLeases(store, settlement, noMedia{}, cfg, now)
	check := func(want bool, wantAvailable int64) {
		t.Helper()
		got, err := leases.GoLiveCheck(context.Background(), e.tenant)
		if err != nil {
			t.Fatal(err)
		}
		if got.Eligible != want || got.AvailableMS != wantAvailable || got.RequiredMS != 135000 {
			t.Fatalf("eligible=%v available=%d required=%d, want eligible=%v available=%d required=135000",
				got.Eligible, got.AvailableMS, got.RequiredMS, want, wantAvailable)
		}
	}

	check(false, 0) // a tenant that never bought anything
	e.grant(200000, "g1")
	check(true, 200000)
	e.usage(65000, "u1")
	check(true, 135000) // exactly the floor
	e.usage(1, "u2")
	check(false, 134999) // one millisecond below it

	if _, err := leases.GoLiveCheck(context.Background(), "not-a-tenant"); err == nil {
		t.Fatal("an invalid tenant id must be an error, never eligible")
	}
}
