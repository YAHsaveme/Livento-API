package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P1-C (round 3) on real Postgres: a reason change closes the old interval and opens the new one in one
// transaction, preserving history. With the flag off the write path is the pre-P0-FB-020 one.
func TestP0MediaIntervalReasonChangeIsAtomicAndFlagOffIsUnchanged(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.evidenceRow("me-rc:" + e.tenant)
		on := e.repo.WithIntervalObservations(true)
		t0 := time.Now().UTC().Truncate(time.Microsecond)
		if err := on.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, domain.MediaReasonIngestUnhealthy, t0, t0); err != nil {
			t.Fatal(err)
		}
		if err := on.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, domain.MediaReasonLiveEndedExternally, t0.Add(20*time.Second), t0.Add(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		list, err := on.ListMediaIntervals(ctx, id)
		if err != nil || len(list) != 2 {
			t.Fatalf("history must be preserved: %+v %v", list, err)
		}
		if list[0].Reason != domain.MediaReasonIngestUnhealthy || list[0].EndedAt == nil || !list[0].EndedAt.Equal(t0.Add(20*time.Second)) {
			t.Fatalf("the old interval must be closed at the change: %+v", list[0])
		}
		if list[1].Reason != domain.MediaReasonLiveEndedExternally || list[1].EndedAt != nil || list[1].LastObservedAt == nil || !list[1].LastObservedAt.Equal(t0.Add(5*time.Second)) {
			t.Fatalf("the new interval must be open with the provider observation time: %+v", list[1])
		}
		// a zero observation never advances (a stored fact read again)
		if err := on.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, domain.MediaReasonLiveEndedExternally, t0.Add(time.Hour), time.Time{}); err != nil {
			t.Fatal(err)
		}
		list, _ = on.ListMediaIntervals(ctx, id)
		if !list[1].LastObservedAt.Equal(t0.Add(5 * time.Second)) {
			t.Fatalf("no observation, no advance: %+v", list[1])
		}
	})
}

func TestP0MediaIntervalFlagOffWritePathIsExactlyTheOldOne(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.evidenceRow("me-off:" + e.tenant)
		off := e.repo.WithIntervalObservations(false)
		t0 := time.Now().UTC().Truncate(time.Microsecond)
		if err := off.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, domain.MediaReasonIngestUnhealthy, t0, t0); err != nil {
			t.Fatal(err)
		}
		if err := off.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, domain.MediaReasonLiveEndedExternally, t0.Add(time.Minute), t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		list, _ := off.ListMediaIntervals(ctx, id)
		if len(list) != 1 || list[0].Reason != domain.MediaReasonIngestUnhealthy || list[0].EndedAt != nil || list[0].LastObservedAt != nil {
			t.Fatalf("flag off must behave exactly as before (DO NOTHING, no observation column): %+v", list)
		}
	})
}
