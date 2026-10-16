package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// P0MediaJoinConfig holds DR-CONFIG-001 implementation defaults. None of these
// values is a business rule: the bounds, the accepted ingest health values and
// the identities are configuration (M3, LS2, H5, H7 are unverified).
type P0MediaJoinConfig struct {
	Enabled              bool
	LiveKitHost          string
	AvatarIdentity       string
	RuntimeAudioIdentity string
	AudioFallback        bool
	AcceptedIngestHealth []string
	AvatarWaitBound      time.Duration
	EgressActiveBound    time.Duration
	OpeningPlaybackBound time.Duration
	Lease                time.Duration
	MaxCleanupAttempts   int
	// PublishRecoveryGrace is how long a publish request may stay without a committed business LIVE
	// before the recovery resolves it (default 30s). GoLive also holds the per-session GoLive lock,
	// which recovery takes, so the grace only keeps recovery out of the way of a running GoLive.
	PublishRecoveryGrace time.Duration
	// PublishObservationWindow is how long after publish_requested_at an UNPUBLISHED reading can still be
	// overtaken by the publish request itself (a timed-out call may land late). It must exceed the
	// provider call deadline plus a margin (default 3 minutes; the internal call deadline is 5 s, the
	// Graph client adds its own bounded retries). Only after it, and only with a second UNPUBLISHED
	// reading UnpublishedRecheckGap after a first one, is the intent considered not applied.
	PublishObservationWindow time.Duration
	UnpublishedRecheckGap    time.Duration
	Interval                 time.Duration
	BatchSize                int
	// LiveGoneDetection (LIVENTO_FAILURE_SUPERVISOR_ENABLED, P0-FB-020) makes the monitor record a
	// definitive "the Live ended outside Livento" answer as an open platform interval. Off, a platform
	// read error is ignored exactly as before.
	LiveGoneDetection bool
	// WarmIngestEvidence makes a READY session keep reading its ingest health in the background, so the
	// connector's remembered preview progress (the stand-in for the stream_health Facebook no longer
	// reports) is fresh when go-live re-checks it. Set by the service, off in unit tests.
	WarmIngestEvidence bool
}

func (c P0MediaJoinConfig) withDefaults() P0MediaJoinConfig {
	if c.AvatarIdentity == "" {
		c.AvatarIdentity = "lemonslice-avatar-agent"
	}
	if len(c.AcceptedIngestHealth) == 0 {
		c.AcceptedIngestHealth = []string{"good", "excellent"}
	}
	if c.AvatarWaitBound <= 0 {
		c.AvatarWaitBound = 2 * time.Minute
	}
	if c.EgressActiveBound <= 0 {
		c.EgressActiveBound = 2 * time.Minute
	}
	if c.OpeningPlaybackBound <= 0 {
		c.OpeningPlaybackBound = 2 * time.Minute
	}
	if c.Lease <= 0 {
		c.Lease = 45 * time.Second
	}
	if c.PublishRecoveryGrace <= 0 {
		c.PublishRecoveryGrace = 30 * time.Second
	}
	if c.PublishObservationWindow <= 0 {
		c.PublishObservationWindow = 3 * time.Minute
	}
	if c.UnpublishedRecheckGap <= 0 {
		c.UnpublishedRecheckGap = 30 * time.Second
	}
	if c.MaxCleanupAttempts <= 0 {
		c.MaxCleanupAttempts = 5
	}
	if c.Interval <= 0 {
		c.Interval = 5 * time.Second
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 25
	}
	return c
}

// P0MediaJoin drives the D5 state machine for Facebook P0 sessions. It is
// idempotent per identity, resumable from its row after a restart, and
// single-flight through the row lease.
type P0MediaJoin struct {
	cfg      P0MediaJoinConfig
	logMu    sync.Mutex
	logSeen  map[string]struct{}
	warming  sync.Map // session id -> in-flight background ingest read
	repo     domain.P0MediaRepository
	lk       MediaLiveKit
	egress   MediaEgressStarter
	platform MediaPlatformClient
	runtime  MediaRuntimeClient
	sessions domain.StreamRepository
	ready    MediaReadyTrigger
	clock    Clock
	logger   *slog.Logger
}

type P0MediaJoinDeps struct {
	Repo     domain.P0MediaRepository
	LiveKit  MediaLiveKit
	Egress   MediaEgressStarter
	Platform MediaPlatformClient
	Runtime  MediaRuntimeClient
	Sessions domain.StreamRepository
	Ready    MediaReadyTrigger
	Clock    Clock
	Logger   *slog.Logger
}

func NewP0MediaJoin(cfg P0MediaJoinConfig, deps P0MediaJoinDeps) *P0MediaJoin {
	if deps.Clock == nil {
		deps.Clock = realClock{}
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return &P0MediaJoin{
		cfg: cfg.withDefaults(), repo: deps.Repo, lk: deps.LiveKit, egress: deps.Egress,
		platform: deps.Platform, runtime: deps.Runtime, sessions: deps.Sessions, ready: deps.Ready,
		clock: deps.Clock, logger: deps.Logger,
	}
}

// Run drives Tick on a ticker until ctx ends. It is the media worker beside the
// stream scheduler.
func (j *P0MediaJoin) Run(ctx context.Context) {
	if !j.cfg.Enabled {
		j.logger.Info("p0 media join disabled")
		return
	}
	j.logger.Info("p0 media join started", "interval", j.cfg.Interval.String())
	ticker := time.NewTicker(j.cfg.Interval)
	defer ticker.Stop()
	for {
		j.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick processes one batch of sessions that need media work.
func (j *P0MediaJoin) Tick(ctx context.Context) {
	if !j.cfg.Enabled {
		return
	}
	items, err := j.repo.ListMediaWork(ctx, j.cfg.BatchSize)
	if err != nil {
		j.logger.Error("p0 media work list failed", "error_class", errClass(err))
		return
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if err := j.ProcessSession(ctx, item.TenantID, item.SessionID); err != nil {
			j.logger.Warn("p0 media join step failed", "stream_session_id", item.SessionID, "error_class", errClass(err))
		}
	}
}

// ProcessSession advances every media row of one session as far as the
// current observations allow.
func (j *P0MediaJoin) ProcessSession(ctx context.Context, tenantID, sessionID string) error {
	session, err := j.sessions.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	rt, hasRuntime, err := j.repo.LoadRuntimeMedia(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	rows, err := j.repo.ListMediaSessions(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	current := ""
	if hasRuntime {
		current, _ = executioncontract.BoundGeneration(rt.RowID, rt.Status, rt.RuntimeSessionID, rt.Metadata)
	}
	var errs []error
	for _, row := range rows {
		if row.State.Terminal() {
			continue
		}
		// A superseded generation, or any terminal business session, is
		// cleaned; it can never mark READY or go live.
		superseded := current != "" && row.Generation != current
		if session.Status.Terminal() || session.Status == domain.StatusEnding || superseded {
			if session.Status == domain.StatusReady && j.pendingPublish(row) {
				continue // an outstanding publish intent: the recovery below owns it (uncapped, never dropped)
			}
			reason := "session_" + string(session.Status)
			if superseded && !session.Status.Terminal() && session.Status != domain.StatusEnding {
				reason = "superseded" // the session's single Live Video still belongs to the current generation
			}
			if err := j.cleanup(ctx, row.MediaIdentity, reason); err != nil {
				errs = append(errs, err)
			}
		}
	}
	// Publish recovery depends only on the durable intent in the row (publish_requested_at, no committed
	// LIVE), NOT on the runtime still being active, the binding still being valid or the row being of the
	// current generation: a Live that may be broadcasting must be ended whatever happened to the runtime.
	if session.Status == domain.StatusReady {
		errs = append(errs, j.recoverPendingPublish(ctx, session, rows))
	}
	switch session.Status {
	case domain.StatusPreparing, domain.StatusReady:
		if current != "" {
			errs = append(errs, j.advance(ctx, session, rt, current))
		}
	case domain.StatusLive, domain.StatusPaused:
		if current != "" {
			errs = append(errs, j.monitor(ctx, session, rt, current))
		}
	}
	return errors.Join(errs...)
}

// warmIngestEvidence reads a READY session's ingest health in the background, outside the row claim (a slow
// provider read must never make go-live see the session as busy), at most one read in flight per session.
// The reading is discarded: only the connector's remembered progress matters.
func (j *P0MediaJoin) warmIngestEvidence(tenantID, sessionID string) {
	if _, busy := j.warming.LoadOrStore(sessionID, struct{}{}); busy {
		return
	}
	go func() {
		defer j.warming.Delete(sessionID)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_, _ = j.platform.LiveHealth(ctx, tenantID, sessionID)
	}()
}

// detachedBound is the worst case of a save that must survive the cancellation of its caller (the
// operation deadline or a client disconnect): one bounded PostgreSQL write, never an open-ended wait.
const detachedBound = 10 * time.Second

// detached returns a context that outlives ctx's cancellation but not detachedBound.
func (j *P0MediaJoin) detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), detachedBound)
}

func (j *P0MediaJoin) saveCheckpoint(ctx context.Context, row *domain.P0MediaSession) error {
	dctx, cancel := j.detached(ctx)
	defer cancel()
	return j.repo.SaveMediaSession(dctx, row, false)
}

// opCtx bounds one claimed operation below the lease, so a worker normally finishes (or gives up)
// before another worker can take the row over. The claim token is what makes the leftover case safe.
func (j *P0MediaJoin) opCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, j.cfg.Lease*2/3)
}

func (j *P0MediaJoin) identity(session *domain.StreamSession, rt domain.RuntimeMediaInfo, generation string) domain.MediaIdentity {
	return domain.MediaIdentity{TenantID: session.TenantID, StreamSessionID: session.ID, RuntimeSessionID: rt.RuntimeSessionID, Generation: generation}
}

// hold saves the row (releasing the lease) and returns the step's error.
func (j *P0MediaJoin) hold(ctx context.Context, row *domain.P0MediaSession, err error) error {
	dctx, cancel := j.detached(ctx)
	defer cancel()
	if saveErr := j.repo.SaveMediaSession(dctx, row, true); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	return err
}

func (j *P0MediaJoin) setState(row *domain.P0MediaSession, state domain.MediaState) {
	if row.State != state {
		row.State, row.StateEnteredAt = state, j.clock.Now()
		row.LastErrorClass = ""
	}
}

func (j *P0MediaJoin) blocker(row *domain.P0MediaSession, class string) {
	if row.LastErrorClass != class {
		j.logger.Warn("p0 media join blocked", "stream_session_id", row.StreamSessionID, "state", row.State, "blocker", class)
	}
	row.LastErrorClass = class
}

// firstLog (the key uses microseconds: Postgres truncates StateEnteredAt to them) reports true once per (session, state entry, persisted blocker), so an alternating
// class does not spam the log. The set is cleared when it grows past 4096 entries.
func (j *P0MediaJoin) firstLog(row *domain.P0MediaSession, persisted string, f providerFailure) bool {
	key := fmt.Sprintf("%s|%d|%s|%s|%d", row.StreamSessionID, row.StateEnteredAt.UnixMicro(), persisted, f.Class, f.HTTPStatus)
	j.logMu.Lock()
	defer j.logMu.Unlock()
	if _, seen := j.logSeen[key]; seen {
		return false
	}
	if j.logSeen == nil || len(j.logSeen) > 4096 {
		j.logSeen = map[string]struct{}{}
	}
	j.logSeen[key] = struct{}{}
	return true
}

// blockerErr is blocker for a failed provider/peer call: it logs a stable error class (and the
// twirp code / HTTP status when known), never the raw error text. When suffix is true the class is
// also persisted as "<blocker>:<class>" so readiness and support can see why (e.g.
// egress_start_failed:quota_exceeded).
func (j *P0MediaJoin) blockerErr(row *domain.P0MediaSession, class string, err error, suffix bool) {
	f := classifyProviderError(err)
	persisted := class
	if suffix && f.Class != "" {
		persisted = class + ":" + f.Class
	}
	if j.firstLog(row, persisted, f) {
		j.logger.Warn("p0 media join blocked", "stream_session_id", row.StreamSessionID, "state", row.State,
			"blocker", class, "error_class", f.Class, "provider_code", f.Code, "http_status", f.HTTPStatus)
	}
	row.LastErrorClass = persisted
}

// advance runs the preparing-phase steps (1)-(7) as far as they can go.
func (j *P0MediaJoin) advance(ctx context.Context, session *domain.StreamSession, rt domain.RuntimeMediaInfo, generation string) error {
	row, ok, err := j.repo.ClaimMediaSession(ctx, j.identity(session, rt, generation), j.clock.Now(), j.cfg.Lease)
	if err != nil || !ok {
		return err
	}
	ctx, cancel := j.opCtx(ctx)
	defer cancel()
	for i := 0; i < 8; i++ {
		before := row.State
		switch row.State {
		case domain.MediaStatePending:
			j.stepBinding(ctx, row, rt)
		case domain.MediaStateAvatarWait:
			j.stepAvatar(ctx, row)
		case domain.MediaStateEgressStarting:
			j.stepEgress(ctx, row)
		case domain.MediaStateIngestCheck:
			j.stepIngest(ctx, row)
		case domain.MediaStateReadinessSubmitted:
			j.stepReady(ctx, session, rt, row)
		case domain.MediaStateReady:
			// Keep the ingest evidence warm: Facebook no longer reports stream_health, so the connector proves
			// ingest by progress BETWEEN polls and a READY session that is not polled would reach go-live
			// with an expired baseline. The reading itself is discarded.
			if row.PublishRequestedAt == nil && j.cfg.WarmIngestEvidence {
				j.warmIngestEvidence(row.TenantID, row.StreamSessionID)
			}
			return j.hold(ctx, row, nil)
		default:
			return j.hold(ctx, row, nil)
		}
		if row.State == before {
			break
		}
	}
	return j.hold(ctx, row, nil)
}

func (j *P0MediaJoin) stepBinding(ctx context.Context, row *domain.P0MediaSession, rt domain.RuntimeMediaInfo) {
	binding, err := j.platform.LiveBinding(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		j.blockerErr(row, "binding_unavailable", err, false)
		return
	}
	if binding.State != domain.MediaPlatformBindingBound || binding.DestinationID == "" || binding.ExternalSessionID == "" {
		j.blocker(row, "binding_not_bound")
		return
	}
	// Same LiveKit deployment as the Runtime, or no egress is ever started.
	if !sameLiveKitHost(rt.LiveKitURL, j.cfg.LiveKitHost) {
		j.blocker(row, "LIVEKIT_DEPLOYMENT_MISMATCH")
		return
	}
	row.BindingID, row.DestinationID, row.ExternalLiveID = binding.BindingID, binding.DestinationID, binding.ExternalSessionID
	row.RoomName = rt.RuntimeSessionID
	j.setState(row, domain.MediaStateAvatarWait)
}

func (j *P0MediaJoin) stepAvatar(ctx context.Context, row *domain.P0MediaSession) {
	source, reason, err := j.observeAvatar(ctx, row.RoomName)
	if err != nil {
		j.blockerErr(row, "livekit_unavailable", err, true)
		return
	}
	if reason != "" {
		if j.clock.Now().Sub(row.StateEnteredAt) > j.cfg.AvatarWaitBound {
			reason = reason + ":avatar_wait_timeout"
		}
		j.blocker(row, reason)
		return
	}
	row.AvatarIdentity, row.SourceID = j.cfg.AvatarIdentity, source
	j.setState(row, domain.MediaStateEgressStarting)
}

func (j *P0MediaJoin) stepEgress(ctx context.Context, row *domain.P0MediaSession) {
	if row.EgressID == "" {
		info, err := j.egress.StartMediaEgress(ctx, row.TenantID, row.StreamSessionID, row.DestinationID)
		if err != nil {
			j.blockerErr(row, "egress_start_failed", err, true)
			return
		}
		row.EgressID = info.EgressID
		// Persist the id at once (lease kept) so a restart resumes this egress.
		if err := j.saveCheckpoint(ctx, row); err != nil {
			j.blocker(row, "persist_failed")
			return
		}
	}
	state, err := j.egressState(ctx, row)
	switch {
	case err != nil:
		j.blockerErr(row, "livekit_unavailable", err, true)
	case state == egressActive:
		j.setState(row, domain.MediaStateIngestCheck)
	case state == egressGone:
		// Failed, aborted or unknown: the next tick starts a fresh egress.
		row.EgressID = ""
		j.blocker(row, "egress_not_active")
	default:
		if j.clock.Now().Sub(row.StateEnteredAt) > j.cfg.EgressActiveBound {
			j.blocker(row, "egress_active_timeout")
		}
	}
}

// ingestRestartDwell is the least time an egress stays under ingest_check before a dead one is replaced.
const ingestRestartDwell = 30 * time.Second

func (j *P0MediaJoin) stepIngest(ctx context.Context, row *domain.P0MediaSession) {
	binding, err := j.platform.LiveBinding(ctx, row.TenantID, row.StreamSessionID)
	if err != nil || binding.DestinationID != row.DestinationID || binding.State != domain.MediaPlatformBindingBound {
		j.blocker(row, "binding_not_bound")
		return
	}
	// An egress that ended (room closed, source gone) can never make the ingest healthy; go back so
	// the avatar is re-observed and a fresh egress started instead of waiting on health forever.
	switch state, err := j.egressState(ctx, row); {
	case err != nil:
		j.blockerErr(row, "livekit_unavailable", err, true)
		return
	case state == egressGone:
		j.blocker(row, "egress_not_active")
		// A replacement only after this egress had its chance (ingest_check dwell), so a stream that
		// keeps dying cannot make the join start a new egress every tick.
		if j.clock.Now().Sub(row.StateEnteredAt) >= ingestRestartDwell {
			row.EgressID = ""
			j.setState(row, domain.MediaStateAvatarWait)
		}
		return
	}
	health, err := j.platform.LiveHealth(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		j.blockerErr(row, "ingest_unavailable", err, false)
		return
	}
	if !j.ingestAcceptable(health) {
		j.blocker(row, "ingest_unhealthy")
		return
	}
	row.ReadinessID = executioncontract.MediaReadinessID(identityOf(row), row.EgressID, row.DestinationID)
	j.setState(row, domain.MediaStateReadinessSubmitted)
}

func (j *P0MediaJoin) stepReady(ctx context.Context, session *domain.StreamSession, rt domain.RuntimeMediaInfo, row *domain.P0MediaSession) {
	view, err := j.runtime.GetExecution(ctx, row.TenantID, row.StreamSessionID)
	if err != nil {
		j.blockerErr(row, "runtime_unavailable", err, false)
		return
	}
	if view.Identity.Generation != row.Generation || view.Identity.RuntimeSessionID != row.RuntimeSessionID {
		j.blocker(row, "stale_generation")
		return
	}
	if view.RuntimeReady && view.ReadinessID != row.ReadinessID {
		j.blocker(row, "readiness_conflict")
		return
	}
	// An avatar can reconnect while egress/ingest preparation is in progress.
	// Refresh all media observations before recording the initial readiness or
	// replaying an accepted readiness whose acknowledgement was lost.
	source, reason := j.recheck(ctx, row, rt)
	if reason != "" {
		j.blocker(row, reason)
		return
	}
	if !executioncontract.SameAvatarSource(row.SourceID, source) {
		j.blocker(row, "source_changed")
		return
	}
	// Submit is idempotent in ai-connector: a replay re-records the D6 metadata
	// without a second Runtime write, so a lost merge heals on retry.
	evidence := j.readyEvidence(row, source)
	if err := j.runtime.SubmitRuntimeReady(ctx, row.TenantID, row.StreamSessionID, evidence); err != nil {
		var rejected *domain.MediaEvidenceError
		if errors.As(err, &rejected) {
			j.blocker(row, "evidence_"+peerCode(rejected.Code))
		} else {
			j.blockerErr(row, "runtime_unavailable", err, false)
		}
		return
	}
	row.SourceID = source
	if row.ReadinessRecordedAt == nil {
		now := j.clock.Now()
		row.ReadinessRecordedAt = &now
	}
	if session.Status == domain.StatusPreparing {
		if _, err := j.ready.ConfirmRuntimeReady(ctx, row.TenantID, row.StreamSessionID, domain.RuntimeCallback{
			Generation: row.Generation, AISessionID: row.RuntimeSessionID, LiveKitURL: rt.LiveKitURL, Reason: "media_ready",
		}); err != nil {
			j.blockerErr(row, "ready_trigger_failed", err, false)
			return
		}
	}
	j.setState(row, domain.MediaStateReady)
}

// ---- observations ----

type egressObservation int

const (
	egressPending egressObservation = iota
	egressActive
	egressGone
)

func (j *P0MediaJoin) egressState(ctx context.Context, row *domain.P0MediaSession) (egressObservation, error) {
	items, err := j.lk.ListEgress(ctx, liventoLiveKit.EgressListOptions{RoomName: row.RoomName, EgressID: row.EgressID})
	if err != nil {
		return egressPending, err
	}
	for _, item := range items {
		if item.GetEgressId() != row.EgressID {
			continue
		}
		switch item.GetStatus() {
		case lkproto.EgressStatus_EGRESS_ACTIVE:
			for _, stream := range egressStreamInfos(item) {
				if stream.GetStatus() == lkproto.StreamInfo_ACTIVE {
					return egressActive, nil
				}
			}
			return egressPending, nil
		case lkproto.EgressStatus_EGRESS_STARTING:
			return egressPending, nil
		default:
			return egressGone, nil
		}
	}
	return egressGone, nil
}

func (j *P0MediaJoin) ingestAcceptable(health domain.MediaLiveHealth) bool {
	value := strings.ToLower(strings.TrimSpace(health.StreamHealth))
	for _, accepted := range j.cfg.AcceptedIngestHealth {
		if value != "" && value == strings.ToLower(strings.TrimSpace(accepted)) {
			return true
		}
	}
	return false
}

// observeAvatar lists the room and applies EvaluateAvatarSource. err is a
// transport failure; reason is a definitive "not ready" verdict.
func (j *P0MediaJoin) observeAvatar(ctx context.Context, room string) (source, reason string, err error) {
	participants, err := j.lk.ListParticipants(ctx, room)
	if err != nil {
		return "", "", err
	}
	source, reason = EvaluateAvatarSource(room, participants, j.cfg.AvatarIdentity, j.cfg.RuntimeAudioIdentity, j.cfg.AudioFallback)
	return source, reason, nil
}

// EvaluateAvatarSource accepts a room only when exactly one avatar identity
// publishes one video track (and one audio track, unless the audio fallback is
// on, in which case exactly one Runtime audio-only publisher supplies it) and
// nothing else publishes media. It returns the D1 source_id or a reason.
func EvaluateAvatarSource(room string, participants []*lkproto.ParticipantInfo, avatarIdentity, runtimeAudioIdentity string, fallback bool) (string, string) {
	var avatar *lkproto.ParticipantInfo
	var extra []*lkproto.ParticipantInfo
	for _, p := range participants {
		if p.GetKind() == lkproto.ParticipantInfo_EGRESS || p.GetState() == lkproto.ParticipantInfo_DISCONNECTED {
			continue
		}
		if p.GetIdentity() == avatarIdentity {
			avatar = p
			continue
		}
		if len(mediaTracks(p)) > 0 {
			extra = append(extra, p)
		}
	}
	if avatar == nil {
		return "", "avatar_missing"
	}
	var videos, audios []*lkproto.TrackInfo
	for _, t := range mediaTracks(avatar) {
		if t.GetType() == lkproto.TrackType_VIDEO {
			videos = append(videos, t)
		} else {
			audios = append(audios, t)
		}
	}
	switch {
	case len(videos) == 0:
		return "", "avatar_video_missing"
	case len(videos) > 1:
		return "", "multiple_avatar_video"
	}
	source := "lk:" + room + "/" + avatarIdentity + "/" + videos[0].GetSid()
	if !fallback {
		if len(extra) > 0 {
			return "", "unexpected_media_publisher"
		}
		switch {
		case len(audios) == 0:
			return "", "avatar_audio_missing"
		case len(audios) > 1:
			return "", "multiple_avatar_audio"
		}
		return source + "+" + audios[0].GetSid(), ""
	}
	// Video-only fallback: the avatar must not also carry audio, and exactly
	// one Runtime participant supplies the single audio track.
	if len(audios) > 0 {
		return "", "double_audio_source"
	}
	if len(extra) != 1 {
		return "", "unexpected_media_publisher"
	}
	runtimeTracks := mediaTracks(extra[0])
	if len(runtimeTracks) != 1 || runtimeTracks[0].GetType() != lkproto.TrackType_AUDIO ||
		(runtimeAudioIdentity != "" && extra[0].GetIdentity() != runtimeAudioIdentity) {
		return "", "unexpected_media_publisher"
	}
	return source + "+" + runtimeTracks[0].GetSid(), ""
}

func mediaTracks(p *lkproto.ParticipantInfo) []*lkproto.TrackInfo {
	var out []*lkproto.TrackInfo
	for _, t := range p.GetTracks() {
		if (t.GetType() == lkproto.TrackType_AUDIO || t.GetType() == lkproto.TrackType_VIDEO) && !t.GetMuted() {
			out = append(out, t)
		}
	}
	return out
}

func sameLiveKitHost(runtimeURL, streamHost string) bool {
	a, b := liveKitHostKey(runtimeURL), liveKitHostKey(streamHost)
	return a != "" && a == b
}

func liveKitHostKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "wss://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	port := parsed.Port()
	if port == "" {
		switch parsed.Scheme {
		case "ws", "http":
			port = "80"
		default:
			port = "443"
		}
	}
	return strings.ToLower(parsed.Hostname()) + ":" + port
}

func identityOf(row *domain.P0MediaSession) executioncontract.Identity {
	return executioncontract.Identity{TenantID: row.TenantID, BusinessSessionID: row.StreamSessionID, RuntimeSessionID: row.RuntimeSessionID, Generation: row.Generation}
}

// errClass keeps logs free of provider detail (URLs, keys).
func errClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, domain.ErrMediaEvidenceRejected):
		return "evidence_rejected"
	case errors.Is(err, domain.ErrMediaClaimStale):
		return "stale_claim"
	case upstreamClass(err) != "":
		return upstreamClass(err)
	case errors.Is(err, domain.ErrSessionNotFound):
		return "session_not_found"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	default:
		return fmt.Sprintf("%T", err)
	}
}

// SetEgressStarter wires the LiveKit runtime usecase, which is built after the
// join because the stream usecase (built first) holds the join as its gate.
func (j *P0MediaJoin) SetEgressStarter(egress MediaEgressStarter) { j.egress = egress }

// SetReadyTrigger wires the stream usecase after construction: the usecase
// holds the join as its media gate, and the join triggers READY through it.
func (j *P0MediaJoin) SetReadyTrigger(ready MediaReadyTrigger) { j.ready = ready }

// peerCode bounds and redacts the error code a peer service answered with before it becomes a blocker class.
func peerCode(code string) string {
	if len(code) > 40 {
		code = code[:40]
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return "invalid"
		}
	}
	return code
}
