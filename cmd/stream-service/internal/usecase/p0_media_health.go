package usecase

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P0-FB-020: read-only media health for the API failure supervisor, and the definitive
// "the Live is gone" classification the monitor records.

// platformStaleAfter is how long a positive platform observation may age before the platform is
// reported unknown. The monitor runs every few seconds, so a minute of silence is a real signal.
const platformStaleAfter = time.Minute

// liveGoneExternally reports a DEFINITIVE answer that the Facebook Live is gone: the read was
// refused as not found or as an incompatible state, and the binding itself says the Live ended,
// failed or no longer exists. Anything else (a provider outage, a timeout, a binding still
// being reconciled) is unknown and never fails a session.
func (j *P0MediaJoin) liveGoneExternally(ctx context.Context, row *domain.P0MediaSession, healthErr error) (gone bool, observedAt time.Time) {
	var upstream *upstreamError
	if !errors.As(healthErr, &upstream) || (upstream.Status != 404 && upstream.Status != 409) {
		return false, time.Time{}
	}
	binding, err := j.platform.LiveBinding(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		var bindErr *upstreamError
		return errors.As(err, &bindErr) && bindErr.Status == 404, time.Time{}
	}
	state := strings.ToLower(strings.TrimSpace(binding.State))
	if state == "ended" || state == "failed" || strings.EqualFold(strings.TrimSpace(binding.ProviderStatus), "VOD") {
		return true, binding.UpdatedAt
	}
	return false, time.Time{}
}

// MediaHealth returns the media health of one execution generation. It reads only: no claim, no
// state change. An unknown generation is domain.ErrMediaSessionNotFound.
func (j *P0MediaJoin) MediaHealth(ctx context.Context, tenantID, sessionID, generation string) (*domain.MediaHealthView, error) {
	rows, err := j.repo.ListMediaSessions(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	var row *domain.P0MediaSession
	for _, candidate := range rows {
		if candidate.Generation == strings.TrimSpace(generation) {
			row = candidate
			break
		}
	}
	if row == nil {
		return nil, domain.ErrMediaSessionNotFound
	}
	intervals, err := j.repo.ListMediaIntervals(ctx, row.MediaIdentity)
	if err != nil {
		return nil, err
	}
	view := &domain.MediaHealthView{Generation: row.Generation, State: string(row.State), Unusable: []domain.MediaInterval{}, Cleanup: row.Cleanup}
	if view.Cleanup.Refs == nil {
		view.Cleanup.Refs = map[string]string{}
	}
	for _, interval := range intervals {
		if interval.EndedAt == nil {
			interval.Reason = safeIntervalReason(interval.Reason)
			view.Unusable = append(view.Unusable, interval)
		}
	}
	mediaOK, platformOK, err := j.repo.MediaLastObserved(ctx, row.MediaIdentity)
	if err != nil && !errors.Is(err, domain.ErrMediaSessionNotFound) {
		return nil, err
	}
	view.MediaLastOKAt, view.PlatformLastOKAt = mediaOK, platformOK
	switch row.State {
	case domain.MediaStatePublished, domain.MediaStateBroadcastEvidenced:
		base := platformOK
		if base == nil {
			base = row.LiveConfirmedAt
		}
		if base != nil && j.clock.Now().Sub(*base) > platformStaleAfter {
			since := base.UTC()
			view.PlatformUnknownSince = &since
		}
	}
	return view, nil
}

// safeIntervalReason keeps only the stable reason words the join writes.
func safeIntervalReason(reason string) string {
	switch {
	case reason == domain.MediaReasonLiveEndedExternally, reason == domain.MediaReasonIngestUnhealthy, reason == domain.MediaReasonEgressNotActive,
		strings.HasPrefix(reason, "avatar_"):
		return reason
	}
	return "unknown"
}
