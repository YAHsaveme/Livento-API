package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/twitchtv/twirp"
)

var _ domain.MediaGoLiveGate = (*P0MediaJoin)(nil)

// Applies reports whether P0 media rules govern this session's READY/GoLive.
func (j *P0MediaJoin) Applies(ctx context.Context, tenantID, sessionID string) (bool, error) {
	if j == nil || !j.cfg.Enabled {
		return false, nil
	}
	return j.repo.IsFacebookP0(ctx, tenantID, sessionID)
}

// currentRow returns the media row of the current bound generation, leased.
func (j *P0MediaJoin) currentRow(ctx context.Context, tenantID, sessionID string) (*domain.P0MediaSession, domain.RuntimeMediaInfo, error) {
	rt, ok, err := j.repo.LoadRuntimeMedia(ctx, tenantID, sessionID)
	if err != nil {
		return nil, rt, err
	}
	generation, bound := "", false
	if ok {
		generation, bound = executioncontract.MediaReadyGeneration(rt.RowID, rt.Status, rt.RuntimeSessionID, rt.Metadata)
	}
	if !bound {
		return nil, rt, domain.ErrMediaReadinessRequired
	}
	row, claimed, err := j.repo.ClaimMediaSession(ctx, domain.MediaIdentity{
		TenantID: tenantID, StreamSessionID: sessionID, RuntimeSessionID: rt.RuntimeSessionID, Generation: generation,
	}, j.clock.Now(), j.cfg.Lease)
	if err != nil {
		return nil, rt, err
	}
	if !claimed {
		return nil, rt, fmt.Errorf("%w: media join is busy", domain.ErrMediaRecheckFailed)
	}
	switch row.State {
	case domain.MediaStateReady, domain.MediaStatePublished, domain.MediaStateBroadcastEvidenced:
		return row, rt, nil
	}
	dctx, dcancel := j.detached(ctx)
	_ = j.repo.SaveMediaSession(dctx, row, true)
	dcancel()
	return nil, rt, domain.ErrMediaReadinessRequired
}

// recheck is the fresh GoLive observation: avatar present, egress ACTIVE,
// ingest acceptable and the binding still this session's unpublished (or
// already published) Live. A transport failure is a failed re-check.
func (j *P0MediaJoin) recheck(ctx context.Context, row *domain.P0MediaSession, rt domain.RuntimeMediaInfo) (string, string) {
	if !sameLiveKitHost(rt.LiveKitURL, j.cfg.LiveKitHost) {
		return "", "LIVEKIT_DEPLOYMENT_MISMATCH"
	}
	state, err := j.egressState(ctx, row)
	if err != nil {
		return "", "livekit_unavailable"
	}
	if state != egressActive {
		return "", "egress_not_active"
	}
	binding, err := j.platform.LiveBinding(ctx, row.TenantID, row.StreamSessionID)
	if err != nil || binding.DestinationID != row.DestinationID || binding.BindingID != row.BindingID ||
		binding.ExternalSessionID != row.ExternalLiveID ||
		(binding.State != domain.MediaPlatformBindingBound && binding.State != domain.MediaPlatformBindingPublished) {
		return "", "binding_not_bound"
	}
	health, err := j.platform.LiveHealth(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		return "", "ingest_unavailable"
	}
	if !j.ingestAcceptable(health) {
		return "", "ingest_unhealthy"
	}
	// Observe tracks last: provider reads above can span an avatar rollover.
	source, reason, err := j.observeAvatar(ctx, row.RoomName)
	if err != nil {
		return "", "livekit_unavailable"
	}
	return source, reason
}

func (j *P0MediaJoin) readyEvidence(row *domain.P0MediaSession, source string) domain.RuntimeReadyEvidence {
	return domain.RuntimeReadyEvidence{
		ExpectedGeneration: row.Generation, ReadinessID: row.ReadinessID, DestinationID: row.DestinationID,
		SourceID: source, EgressID: row.EgressID, MediaReady: true, PlatformReady: true, OccurredAt: j.clock.Now(),
	}
}

// renewSource keeps readiness correlated across a reconnect. The Runtime accepts
// this only in READY before start intent; its acknowledgement includes the D6 merge.
func (j *P0MediaJoin) renewSource(ctx context.Context, row *domain.P0MediaSession, source string) string {
	if row.State != domain.MediaStateReady || row.PublishRequestedAt != nil || row.LiveConfirmedAt != nil ||
		row.MediaEvidenceID != "" {
		if source == row.SourceID {
			return "" // a publish replay cannot rewrite its readiness
		}
		return "source_changed"
	}
	if !executioncontract.SameAvatarSource(row.SourceID, source) {
		return "source_changed"
	}
	// Reconcile even an unchanged row source: a prior lost acknowledgement may
	// have renewed the Runtime while leaving this row on its previous source.
	if err := j.runtime.SubmitRuntimeReady(ctx, row.TenantID, row.StreamSessionID, j.readyEvidence(row, source)); err != nil {
		var rejected *domain.MediaEvidenceError
		if errors.As(err, &rejected) {
			return "evidence_" + peerCode(rejected.Code)
		}
		return "runtime_unavailable"
	}
	if source == row.SourceID {
		return ""
	}
	row.SourceID = source
	if err := j.saveCheckpoint(ctx, row); err != nil {
		return "persist_failed"
	}
	j.logger.Info("p0 media source renewed", "stream_session_id", row.StreamSessionID, "generation", row.Generation)
	return ""
}

// PrepareGoLive re-checks media, publishes the Live and confirms it is LIVE
// (M1). Any failure before publish leaves the Live unpublished and the session
// READY; the caller runs FaultCleanup if the READY -> live transition fails.
func (j *P0MediaJoin) PrepareGoLive(ctx context.Context, tenantID, sessionID string) error {
	row, rt, err := j.currentRow(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	ctx, cancel := j.opCtx(ctx)
	defer cancel()
	if err := j.freshSessionOK(ctx, tenantID, sessionID); err != nil {
		return j.hold(ctx, row, err)
	}
	source, reason := j.recheck(ctx, row, rt)
	if reason == "" {
		reason = j.renewSource(ctx, row, source)
	}
	if reason != "" {
		j.blocker(row, "recheck_"+reason)
		_ = j.hold(ctx, row, nil)
		return fmt.Errorf("%w: %s", domain.ErrMediaRecheckFailed, reason)
	}
	if row.LiveConfirmedAt != nil {
		// A replayed GoLive after a crash: the Live is already confirmed.
		return j.hold(ctx, row, nil)
	}
	// Defense in depth: the recheck above can take seconds; a session fenced, ended or unbound since
	// the caller's read must not publish.
	if err := j.freshSessionOK(ctx, tenantID, sessionID); err != nil {
		return j.hold(ctx, row, err)
	}
	// A source can roll again while its renewed evidence is being recorded. Never
	// publish with a known mismatch; the next attempt renews the newest source.
	currentSource, avatarReason, avatarErr := j.observeAvatar(ctx, row.RoomName)
	if avatarErr != nil {
		avatarReason = "livekit_unavailable"
	} else if avatarReason == "" && currentSource != row.SourceID {
		avatarReason = "source_changed"
	}
	if avatarReason != "" {
		j.blocker(row, "recheck_"+avatarReason)
		_ = j.hold(ctx, row, nil)
		return fmt.Errorf("%w: %s", domain.ErrMediaRecheckFailed, avatarReason)
	}
	now := j.clock.Now()
	// Recorded before the call: an ambiguous publish must still be ended.
	row.PublishRequestedAt = &now
	delete(row.Cleanup.Refs, refUnpublishedFirst) // a new request restarts the observation
	delete(row.Cleanup.Refs, refUnpublishedLast)
	if err := j.saveCheckpoint(ctx, row); err != nil {
		return j.hold(ctx, row, err)
	}
	binding, err := j.platform.Publish(ctx, tenantID, sessionID)
	if err != nil {
		j.blocker(row, "publish_failed")
		_ = j.hold(ctx, row, nil)
		return fmt.Errorf("%w: %s", domain.ErrMediaPublishFailed, errClass(err))
	}
	if binding.State != domain.MediaPlatformBindingPublished {
		// Accepted but not confirmed LIVE: do not leave a possibly visible Live.
		dctx, dcancel := j.detached(ctx)
		_, _ = j.platform.End(dctx, tenantID, sessionID)
		dcancel()
		j.blocker(row, "publish_unconfirmed")
		_ = j.hold(ctx, row, nil)
		return fmt.Errorf("%w: not confirmed LIVE", domain.ErrMediaPublishFailed)
	}
	confirmed := j.clock.Now()
	row.LiveConfirmedAt = &confirmed
	j.setState(row, domain.MediaStatePublished)
	return j.hold(ctx, row, nil)
}

func (j *P0MediaJoin) freshSessionOK(ctx context.Context, tenantID, sessionID string) error {
	session, readiness, err := j.sessions.GetSessionReadiness(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	if err := requireFrom(session.Status, domain.StatusReady); err != nil {
		return err
	}
	if !readiness.FacebookP0() {
		return nil
	}
	if err := readiness.FacebookBindingError(); err != nil {
		return err
	}
	if _, ok := readiness.MediaReadyGeneration(); !ok {
		return domain.ErrMediaReadinessRequired
	}
	return nil
}

// MediaLive is read-only: the runtime metadata keeps its readiness evidence after recovery or fault
// cleanup ended the Live and stopped the egress, so the view also needs a live media row.
func (j *P0MediaJoin) MediaLive(ctx context.Context, tenantID, sessionID, generation string) bool {
	rows, err := j.repo.ListMediaSessions(ctx, tenantID, sessionID)
	if err != nil {
		return false
	}
	for _, row := range rows {
		switch row.State {
		case domain.MediaStateReady, domain.MediaStatePublished, domain.MediaStateBroadcastEvidenced:
			if row.Generation == generation {
				return true
			}
		}
	}
	return false
}

// ingestBlockerAfter is how long the Facebook ingest may stay unseen before Studio is told why.
const ingestBlockerAfter = 60 * time.Second

// MediaBlocker names why a preparing session is not ready when it is the Facebook side that cannot
// see the stream (egress running, ingest empty). Read-only; "" when there is nothing to say.
func (j *P0MediaJoin) MediaBlocker(ctx context.Context, tenantID, sessionID string) string {
	rows, err := j.repo.ListMediaSessions(ctx, tenantID, sessionID)
	if err != nil {
		return ""
	}
	for _, row := range rows {
		if row.State == domain.MediaStateIngestCheck && row.LastErrorClass == "ingest_unhealthy" &&
			j.clock.Now().Sub(row.StateEnteredAt) >= ingestBlockerAfter {
			return "facebook_ingest_not_received"
		}
	}
	return ""
}

// FaultCleanup runs when publish succeeded but ready -> live did not: stop
// egress, end the Live and audit. The business outcome is not rewritten.
func (j *P0MediaJoin) FaultCleanup(ctx context.Context, tenantID, sessionID, reason string) {
	rows, err := j.repo.ListMediaSessions(ctx, tenantID, sessionID)
	if err != nil {
		j.logger.Error("p0 media fault cleanup: list failed", "stream_session_id", sessionID, "error_class", errClass(err))
		return
	}
	for _, row := range rows {
		if row.State.Terminal() {
			continue
		}
		j.logger.Warn("p0 media fault cleanup", "stream_session_id", sessionID, "generation", row.Generation, "reason", reason)
		if err := j.cleanup(context.WithoutCancel(ctx), row.MediaIdentity, "fault_"+reason); err != nil {
			j.logger.Error("p0 media fault cleanup incomplete", "stream_session_id", sessionID, "error_class", errClass(err))
		}
	}
}

// monitor watches a live session: it appends unusable intervals from egress,
// ingest and avatar observations and submits first_ai_broadcast once.
func (j *P0MediaJoin) monitor(ctx context.Context, session *domain.StreamSession, rt domain.RuntimeMediaInfo, generation string) error {
	row, ok, err := j.repo.ClaimMediaSession(ctx, j.identity(session, rt, generation), j.clock.Now(), j.cfg.Lease)
	if err != nil || !ok {
		return err
	}
	ctx, cancel := j.opCtx(ctx)
	defer cancel()
	if row.State != domain.MediaStatePublished && row.State != domain.MediaStateBroadcastEvidenced {
		return j.hold(ctx, row, nil)
	}
	now := j.clock.Now()
	mediaOK := j.observeMedia(ctx, row, now)
	j.observePlatform(ctx, row, now)
	if row.State == domain.MediaStatePublished && row.MediaEvidenceID == "" {
		j.firstBroadcast(ctx, row, mediaOK)
	}
	return j.hold(ctx, row, nil)
}

// observeMedia returns whether the media path is known to be healthy. An
// unknown observation (transport error) changes nothing.
func (j *P0MediaJoin) observeMedia(ctx context.Context, row *domain.P0MediaSession, now time.Time) bool {
	_, reason, avatarErr := j.observeAvatar(ctx, row.RoomName)
	state, egressErr := j.egressState(ctx, row)
	switch {
	case avatarErr == nil && reason != "":
		_ = j.repo.OpenMediaInterval(ctx, row.MediaIdentity, domain.MediaSourceMedia, "avatar_"+reason, now, now)
		return false
	case egressErr == nil && state != egressActive:
		_ = j.repo.OpenMediaInterval(ctx, row.MediaIdentity, domain.MediaSourceMedia, "egress_not_active", now, now)
		return false
	case avatarErr == nil && egressErr == nil:
		_ = j.repo.CloseMediaInterval(ctx, row.MediaIdentity, domain.MediaSourceMedia, now)
		_ = j.repo.MarkMediaObservedOK(ctx, row.MediaIdentity, domain.MediaSourceMedia, now)
		return true
	}
	return false
}

func (j *P0MediaJoin) observePlatform(ctx context.Context, row *domain.P0MediaSession, now time.Time) {
	health, err := j.platform.LiveHealth(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		// A transient provider error stays unknown. Only a definitive answer (the binding is gone or
		// the Live ended outside Livento) is recorded, so the API failure supervisor can fail the
		// session (P0-FB-020 F7) without mistaking an outage for a deleted Live.
		if j.cfg.LiveGoneDetection {
			if gone, observedAt := j.liveGoneExternally(ctx, row, err); gone {
				// observedAt is the STORED binding's own change time (zero when the binding is gone): re-reading
				// the same stored fact never advances it, and a failing read leaves the old value alone.
				_ = j.repo.OpenMediaInterval(ctx, row.MediaIdentity, domain.MediaSourcePlatform, domain.MediaReasonLiveEndedExternally, now, observedAt)
			}
		}
		return
	}
	if j.ingestAcceptable(health) {
		_ = j.repo.CloseMediaInterval(ctx, row.MediaIdentity, domain.MediaSourcePlatform, now)
		_ = j.repo.MarkMediaObservedOK(ctx, row.MediaIdentity, domain.MediaSourcePlatform, now)
		return
	}
	// Facebook no longer reports stream_health for API-created Lives, and the preview manifest that
	// stands in for it before publish is not available once the Live is published. A published Live
	// with NO reported health is unknown: it neither refreshes a failure nor marks the platform healthy.
	// An explicit non-good value, or a Live that is no longer LIVE, is still unhealthy.
	if strings.TrimSpace(health.StreamHealth) == "" {
		switch strings.ToUpper(strings.TrimSpace(health.ProviderStatus)) {
		case "LIVE", "LIVE_NOW":
			return
		}
	}
	_ = j.repo.OpenMediaInterval(ctx, row.MediaIdentity, domain.MediaSourcePlatform, "ingest_unhealthy", now, now)
}

// firstBroadcast correlates the Runtime opening receipt with the confirmed
// Live and egress (D2). The Runtime cross-checks the receipt itself; the
// evidence row is stored only after the Runtime accepts it.
func (j *P0MediaJoin) firstBroadcast(ctx context.Context, row *domain.P0MediaSession, mediaOK bool) {
	if row.LiveConfirmedAt == nil {
		return
	}
	view, err := j.runtime.GetExecution(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		return
	}
	opening := view.Opening
	if view.Identity.Generation != row.Generation || view.Identity.RuntimeSessionID != row.RuntimeSessionID ||
		view.ReadinessID != row.ReadinessID || opening == nil || opening.PlaybackStartedAt == nil ||
		opening.OpeningTurnID == "" || opening.OpeningTurnID != view.OpeningTurnID || opening.MediaUtteranceID == "" || !mediaOK {
		if j.clock.Now().Sub(*row.LiveConfirmedAt) > j.cfg.OpeningPlaybackBound {
			// Alert only: no evidence means no billing start; 010 does not fail the session.
			j.blocker(row, "opening_playback_missing")
		}
		return
	}
	firstBroadcastAt := *opening.PlaybackStartedAt
	if row.LiveConfirmedAt.After(firstBroadcastAt) {
		firstBroadcastAt = *row.LiveConfirmedAt
	}
	id := executioncontract.MediaEvidenceID(identityOf(row), row.EgressID, opening.OpeningTurnID, opening.MediaUtteranceID)
	err = j.runtime.SubmitFirstBroadcast(ctx, row.TenantID, row.StreamSessionID, domain.FirstBroadcastEvidence{
		ExpectedGeneration: row.Generation, ReadinessID: row.ReadinessID, DestinationID: row.DestinationID, SourceID: row.SourceID,
		OpeningTurnID: opening.OpeningTurnID, MediaUtteranceID: opening.MediaUtteranceID, MediaEvidenceID: id, OccurredAt: firstBroadcastAt,
	})
	if err != nil {
		var rejected *domain.MediaEvidenceError
		switch {
		case errors.As(err, &rejected) && rejected.Code == "already_live" && view.FirstPlayableEvidenceID == id:
			// A replay after a lost response: same identity, store it once.
		case errors.As(err, &rejected):
			j.blocker(row, "evidence_"+peerCode(rejected.Code))
			return
		default:
			j.blocker(row, "runtime_unavailable")
			return
		}
	}
	stored, _, err := j.repo.RecordMediaEvidence(ctx, row.MediaIdentity, id, opening.OpeningTurnID, opening.MediaUtteranceID, firstBroadcastAt)
	if err != nil {
		j.blocker(row, "persist_failed")
		return
	}
	row.MediaEvidenceID, row.OpeningTurnID, row.MediaUtteranceID, row.FirstBroadcastAt =
		stored.MediaEvidenceID, stored.OpeningTurnID, stored.MediaUtteranceID, stored.FirstBroadcastAt
	j.setState(row, domain.MediaStateBroadcastEvidenced)
}

// ---- cleanup ----

const (
	refDelegatedMedia = "delegated:ai-connector-lifecycle"
	refDelegatedRoom  = "delegated:terminate-session"
)

// cleanup stops egress, ends the Facebook Live (only if a publish was ever
// requested) and records each result in cleanup.refs. Every step is idempotent
// and bounded; a failure never rewrites the business outcome (C-TERMINAL-001).
func (j *P0MediaJoin) cleanup(ctx context.Context, id domain.MediaIdentity, reason string) error {
	row, ok, err := j.repo.ClaimMediaSession(ctx, id, j.clock.Now(), j.cfg.Lease)
	if err != nil || !ok {
		return err
	}
	return j.cleanupClaimed(ctx, row, reason, true)
}

// cleanupClaimed runs the cleanup steps for a row this worker holds the claim on. capped=false never
// gives up (state stays cleaning, retried every tick): used where a Facebook Live may still be
// broadcasting while the business session cannot end it (publish recovery on a READY session).
func (j *P0MediaJoin) cleanupClaimed(ctx context.Context, row *domain.P0MediaSession, reason string, capped bool) error {
	ctx, cancel := j.opCtx(ctx)
	defer cancel()
	id := row.MediaIdentity
	// A Facebook Live may be broadcasting whenever a publish was requested: that cleanup never gives up
	// (the row never turns failed), but it backs off between failed attempts instead of retrying every tick.
	if row.PublishRequestedAt != nil {
		capped = false
	}
	if !capped && row.State == domain.MediaStateCleaning && !j.cleanupDue(row) {
		return j.hold(ctx, row, nil)
	}
	if row.State.Terminal() {
		return j.hold(ctx, row, nil)
	}
	j.setState(row, domain.MediaStateCleaning)
	c := &row.Cleanup
	if c.Refs == nil {
		c.Refs = map[string]string{}
	}
	c.Attempts++
	var stepErrs []error
	if !doneRef(c.Refs["egress"]) {
		switch {
		case row.EgressID == "":
			c.Refs["egress"] = "absent"
		default:
			if _, err := j.lk.StopEgress(ctx, row.EgressID); err != nil && !benignEgressStop(err) {
				c.Refs["egress"] = "error"
				stepErrs = append(stepErrs, fmt.Errorf("stop egress: %s", errClass(err)))
			} else {
				c.Refs["egress"] = "stopped"
			}
		}
	}
	if !doneRef(c.Refs["platform_live"]) {
		switch {
		case row.PublishRequestedAt == nil && (row.BindingID == "" || !strings.HasPrefix(reason, "session_")):
			c.Refs["platform_live"] = "not_published"
		case row.PublishRequestedAt == nil:
			// The business session is over and nothing was published, but its Live Video would
			// otherwise stay UNPUBLISHED on the Page forever. Best effort: a failure here never blocks cleanup.
			if _, err := j.platform.End(ctx, row.TenantID, row.StreamSessionID); err != nil {
				j.logger.Warn("p0 media cleanup: could not end the unpublished Live", "stream_session_id", row.StreamSessionID, "error_class", errClass(err))
				c.Refs["platform_live"] = "not_published"
			} else {
				c.Refs["platform_live"] = "ended"
			}
		default:
			if _, err := j.platform.End(ctx, row.TenantID, row.StreamSessionID); err != nil {
				c.Refs["platform_live"] = "error"
				stepErrs = append(stepErrs, fmt.Errorf("end platform live: %s", errClass(err)))
			} else {
				c.Refs["platform_live"] = "ended"
			}
		}
	}
	c.Refs["media"], c.Refs["livekit_room"] = refDelegatedMedia, refDelegatedRoom
	now := j.clock.Now()
	_ = j.repo.CloseMediaInterval(ctx, id, domain.MediaSourceMedia, now)
	_ = j.repo.CloseMediaInterval(ctx, id, domain.MediaSourcePlatform, now)
	switch {
	case len(stepErrs) == 0:
		c.Status, c.LastErrorClass = domain.MediaCleanupDone, ""
		row.LastErrorClass = strings.TrimSpace(reason)
		j.setState(row, domain.MediaStateCleaned)
		row.LastErrorClass = ""
	case capped && c.Attempts >= j.cfg.MaxCleanupAttempts:
		c.Status, c.LastErrorClass = domain.MediaCleanupFailed, "cleanup_failed"
		j.setState(row, domain.MediaStateFailed)
		row.LastErrorClass = "cleanup_failed"
		j.logger.Error("p0 media cleanup failed", "stream_session_id", row.StreamSessionID, "attempts", c.Attempts)
	default:
		c.LastErrorClass = "cleanup_retry"
		if !capped {
			wait := j.cleanupBackoff(c.Attempts)
			c.Refs[refNextAttempt] = j.clock.Now().Add(wait).UTC().Format(time.RFC3339)
			j.logger.Error("p0 media cleanup unresolved; retrying with backoff",
				"audit", "publish_recovery", "outcome", "unresolved", "stream_session_id", row.StreamSessionID,
				"attempts", c.Attempts, "retry_in", wait.String(), "error_class", errClass(errors.Join(stepErrs...)))
		}
	}
	if len(stepErrs) == 0 {
		delete(c.Refs, refNextAttempt)
	}
	return j.hold(ctx, row, errors.Join(stepErrs...))
}

const refNextAttempt = "next_attempt_at"

// cleanupBackoff doubles from 5 s per failed attempt, capped at 5 minutes.
func (j *P0MediaJoin) cleanupBackoff(attempts int) time.Duration {
	wait := 5 * time.Second
	for i := 1; i < attempts && wait < 5*time.Minute; i++ {
		wait *= 2
	}
	return min(wait, 5*time.Minute)
}

func (j *P0MediaJoin) cleanupDue(row *domain.P0MediaSession) bool {
	at, err := time.Parse(time.RFC3339, row.Cleanup.Refs[refNextAttempt])
	return err != nil || !j.clock.Now().Before(at)
}

func doneRef(value string) bool {
	return value == "stopped" || value == "absent" || value == "ended" || value == "not_published"
}

// benignEgressStop trusts only the provider's own twirp code: NotFound (gone) or FailedPrecondition
// (already complete). Error text is never inspected: a proxy "404 page not found" or "intended" proves nothing.
func benignEgressStop(err error) bool {
	var te twirp.Error
	if !errors.As(err, &te) {
		return false
	}
	return te.Code() == twirp.NotFound || te.Code() == twirp.FailedPrecondition
}

// ---- publish recovery (F2) ----

// pendingPublish reports a row whose Facebook publish was requested but whose business LIVE never
// committed: publish_requested_at is set on a READY session. Such a row is either still being worked
// by a GoLive (recent) or an ambiguous publish: the request was sent and the response, the
// confirmation GET or the persistence failed, so a Live may be broadcasting under a READY session.
func (j *P0MediaJoin) pendingPublish(row *domain.P0MediaSession) bool {
	if row.State.Terminal() || row.PublishRequestedAt == nil {
		return false
	}
	if row.State == domain.MediaStateCleaning {
		return true // recovery (or a fault cleanup) started and is not finished: keep going
	}
	return j.clock.Now().Sub(*row.PublishRequestedAt) >= j.cfg.PublishRecoveryGrace
}

// recoverPendingPublish is durable and idempotent: all of its state is in the media row (state
// cleaning plus cleanup.refs), so a restart or a second reconciler continues where it stopped and
// never ends the Live or stops the egress twice (each step records its result).
func (j *P0MediaJoin) recoverPendingPublish(ctx context.Context, session *domain.StreamSession, rows []*domain.P0MediaSession) error {
	pending := false
	for _, row := range rows {
		pending = pending || j.pendingPublish(row)
	}
	if !pending {
		return nil
	}
	run := func() error { return j.recoverPendingPublishLocked(ctx, session) }
	// Take the same per-session lock GoLive holds, so a GoLive that is still publishing is never
	// recovered under its feet, and the session status below is read inside the lock.
	if locker, ok := j.sessions.(domain.GoLiveLocker); ok {
		return locker.WithGoLiveLock(ctx, session.TenantID, session.ID, run)
	}
	return run()
}

func (j *P0MediaJoin) recoverPendingPublishLocked(ctx context.Context, session *domain.StreamSession) error {
	current, err := j.sessions.GetSession(ctx, session.TenantID, session.ID)
	if err != nil {
		return err
	}
	if current.Status != domain.StatusReady {
		return nil // LIVE: the monitor owns it; terminal: the terminal cleanup owns it
	}
	rows, err := j.repo.ListMediaSessions(ctx, session.TenantID, session.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, listed := range rows {
		if !j.pendingPublish(listed) {
			continue
		}
		row, ok, err := j.repo.ClaimMediaSession(ctx, listed.MediaIdentity, j.clock.Now(), j.cfg.Lease)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue // another worker holds it
		}
		if !j.pendingPublish(row) { // resolved by someone else meanwhile
			errs = append(errs, j.hold(ctx, row, nil))
			continue
		}
		errs = append(errs, j.resolvePublish(ctx, row))
	}
	return errors.Join(errs...)
}

// resolvePublish decides from Facebook's own state, read through the ownership-proven route (the
// platform-connector verifies the Live belongs to the bound Page before it answers):
//   - UNPUBLISHED: the publish never took effect. The marker is cleared and the READY session and
//     its egress stay as they are (the owner can GoLive again).
//   - anything else, including a failed read: the Live may be broadcasting under a READY session.
//     It is ended and the egress stopped (cleanup refs make each step run once), never completed
//     into LIVE from here: a business LIVE is the owner's GoLive, not a worker's guess.
func (j *P0MediaJoin) resolvePublish(ctx context.Context, row *domain.P0MediaSession) error {
	ctx, cancel := j.opCtx(ctx)
	defer cancel()
	if row.Cleanup.Refs == nil {
		row.Cleanup.Refs = map[string]string{}
	}
	if row.State != domain.MediaStateCleaning {
		if last, ok := refTime(row, refUnpublishedLast); ok && j.clock.Now().Sub(last) < j.cfg.UnpublishedRecheckGap/2 {
			return j.hold(ctx, row, nil) // read recently: do not hammer the provider every tick
		}
		health, err := j.platform.LiveHealth(ctx, row.TenantID, row.StreamSessionID)
		if err == nil && strings.EqualFold(strings.TrimSpace(health.ProviderStatus), "UNPUBLISHED") {
			return j.observeUnpublished(ctx, row)
		}
		j.logger.Error("p0 media publish recovery: ending the Live and stopping the egress",
			"audit", "publish_recovery", "outcome", "ending_live", "stream_session_id", row.StreamSessionID,
			"generation", row.Generation, "provider_read", errClass(err))
	}
	row.Cleanup.Refs["recovery"] = "ended_by_publish_recovery"
	if err := j.cleanupClaimed(ctx, row, "publish_recovery", false); err != nil {
		j.logger.Error("p0 media publish recovery incomplete; retried every tick",
			"audit", "publish_recovery", "outcome", "unresolved", "stream_session_id", row.StreamSessionID, "error_class", errClass(err))
		return err
	}
	return nil
}

const (
	refUnpublishedFirst = "unpublished_first_at"
	refUnpublishedLast  = "unpublished_last_at"
)

func refTime(row *domain.P0MediaSession, key string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, row.Cleanup.Refs[key])
	return t, err == nil
}

// observeUnpublished handles an UNPUBLISHED reading of a Live whose publish was requested. One such
// reading proves nothing: the request may still be in flight and land later. The intent is cleared only
// when (1) the observation window since publish_requested_at has passed, so the request can no longer be
// outstanding, AND (2) this is at least the second UNPUBLISHED reading, UnpublishedRecheckGap after the
// first. Any other reading (LIVE, anything unknown, a read error) takes the end-and-stop path, which is
// the safe default: the Live is Livento-created, so ending it is always allowed.
func (j *P0MediaJoin) observeUnpublished(ctx context.Context, row *domain.P0MediaSession) error {
	now := j.clock.Now()
	if row.Cleanup.Refs == nil {
		row.Cleanup.Refs = map[string]string{}
	}
	stamp := now.UTC().Format(time.RFC3339)
	first, seen := refTime(row, refUnpublishedFirst)
	if !seen {
		row.Cleanup.Refs[refUnpublishedFirst], row.Cleanup.Refs[refUnpublishedLast] = stamp, stamp
		j.blocker(row, "publish_unconfirmed_observing")
		return j.hold(ctx, row, nil)
	}
	row.Cleanup.Refs[refUnpublishedLast] = stamp
	if now.Sub(first) < j.cfg.UnpublishedRecheckGap || now.Sub(*row.PublishRequestedAt) < j.cfg.PublishObservationWindow {
		return j.hold(ctx, row, nil)
	}
	j.logger.Warn("p0 media publish recovery: two UNPUBLISHED readings after the observation window; the publish did not take effect",
		"audit", "publish_recovery", "outcome", "publish_not_applied", "stream_session_id", row.StreamSessionID, "generation", row.Generation)
	row.PublishRequestedAt = nil
	row.Cleanup.Refs["recovery"] = "publish_not_applied"
	delete(row.Cleanup.Refs, refUnpublishedFirst)
	delete(row.Cleanup.Refs, refUnpublishedLast)
	j.blocker(row, "publish_recovered_not_applied")
	return j.hold(ctx, row, nil)
}
