package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P0-FB-020: the read-only last-observation read used by the media health view.

func TestP0MediaLastObservedIsReadOnlyTenantScopedAndNilBeforeAnyObservation(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.evidenceRow("me-lo:" + e.tenant)
		media, platform, err := e.repo.MediaLastObserved(ctx, id)
		if err != nil || media != nil || platform != nil {
			t.Fatalf("before any observation both are nil: %v %v %v", media, platform, err)
		}
		t0 := time.Now().UTC().Truncate(time.Microsecond)
		if err := e.repo.MarkMediaObservedOK(ctx, id, domain.MediaSourcePlatform, t0); err != nil {
			t.Fatal(err)
		}
		media, platform, err = e.repo.MediaLastObserved(ctx, id)
		if err != nil || media != nil || platform == nil || !platform.Equal(t0) {
			t.Fatalf("platform only: %v %v %v", media, platform, err)
		}
		if err := e.repo.MarkMediaObservedOK(ctx, id, domain.MediaSourceMedia, t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		media, platform, err = e.repo.MediaLastObserved(ctx, id)
		if err != nil || media == nil || !media.Equal(t0.Add(time.Second)) || platform == nil || !platform.Equal(t0) {
			t.Fatalf("both: %v %v %v", media, platform, err)
		}
		// another tenant's identity reads nothing, and an unknown generation is not found
		other := id
		other.TenantID = "99999999-9999-4999-8999-999999999999"
		if _, _, err := e.repo.MediaLastObserved(ctx, other); !errors.Is(err, domain.ErrMediaSessionNotFound) {
			t.Fatalf("a foreign tenant must not read this row: %v", err)
		}
		missing := id
		missing.Generation = "no-such-generation"
		if _, _, err := e.repo.MediaLastObserved(ctx, missing); !errors.Is(err, domain.ErrMediaSessionNotFound) {
			t.Fatalf("unknown generation: %v", err)
		}
	})
}
