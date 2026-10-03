package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P0-FB-020: every definitive provider observation of an open interval records its own time.
func TestP0MediaIntervalRecordsTheProviderObservationTimeForwardOnlyAndPerReason(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.evidenceRow("me-obs:" + e.tenant)
		t0 := time.Now().UTC().Truncate(time.Microsecond)
		open := func(reason string, at time.Time) {
			t.Helper()
			if err := e.repo.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, reason, at); err != nil {
				t.Fatal(err)
			}
		}
		observed := func() *domain.MediaInterval {
			t.Helper()
			list, err := e.repo.ListMediaIntervals(ctx, id)
			if err != nil || len(list) != 1 {
				t.Fatalf("intervals: %+v %v", list, err)
			}
			return &list[0]
		}
		open(domain.MediaReasonLiveEndedExternally, t0)
		if got := observed(); got.LastObservedAt == nil || !got.LastObservedAt.Equal(t0) || !got.StartedAt.Equal(t0) {
			t.Fatalf("first observation: %+v", got)
		}
		open(domain.MediaReasonLiveEndedExternally, t0.Add(30*time.Second)) // a later definitive reading
		if got := observed(); !got.LastObservedAt.Equal(t0.Add(30*time.Second)) || !got.StartedAt.Equal(t0) {
			t.Fatalf("a later reading must move last_observed_at only: %+v", got)
		}
		open(domain.MediaReasonLiveEndedExternally, t0.Add(10*time.Second)) // an older one never moves it back
		if got := observed(); !got.LastObservedAt.Equal(t0.Add(30 * time.Second)) {
			t.Fatalf("it only moves forward: %+v", got)
		}
		open(domain.MediaReasonIngestUnhealthy, t0.Add(time.Minute)) // another reason is NOT this interval's observation
		if got := observed(); got.Reason != domain.MediaReasonLiveEndedExternally || !got.LastObservedAt.Equal(t0.Add(30*time.Second)) {
			t.Fatalf("a different reason must not bump the open interval: %+v", got)
		}
		if err := e.repo.CloseMediaInterval(ctx, id, domain.MediaSourcePlatform, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got := observed(); got.EndedAt == nil || !got.LastObservedAt.Equal(t0.Add(30*time.Second)) {
			t.Fatalf("closing keeps the last observation: %+v", got)
		}
		// the close-once guard still holds for every other column
		if err := e.tenantExec(`UPDATE p0_media_health_intervals SET reason = 'x' WHERE tenant_id = $1`, e.tenant); err == nil {
			t.Fatal("reason must stay immutable")
		}
	})
}
