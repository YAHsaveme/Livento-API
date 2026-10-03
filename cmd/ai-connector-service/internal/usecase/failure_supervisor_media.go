package usecase

import (
	"context"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

// MediaHealth is the stream-service view of one execution's media and platform observations
// (P0-FB-010 rows), read-only. It never carries a stream URL or key.
type MediaHealth struct {
	// Unusable lists the currently open unusable intervals.
	Unusable []MediaUnusable
	// LiveGone is true when the latest platform answer was definitive: the Facebook Live is
	// ended, deleted or otherwise gone outside Livento.
	LiveGone bool
}

// MediaUnusable is one open interval: Source is "media" or "platform".
type MediaUnusable struct {
	Source string
	Reason string
	Since  time.Time
}

// SupervisorMedia reads the media health of an execution. An error is unknown, never proof.
type SupervisorMedia interface {
	MediaHealth(ctx context.Context, identity executioncontract.Identity) (MediaHealth, error)
}

// observeMedia applies F5-F7 (filled in by the media slice; a no-op without a media reader).
func (s *FailureSupervisor) observeMedia(ctx context.Context, identity executioncontract.Identity, st *supervisorState, state executioncontract.State, now time.Time) {
	if s.deps.Media == nil {
		return
	}
}
