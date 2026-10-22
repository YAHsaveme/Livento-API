package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

const (
	defaultMaxScheduledDuration = 12 * time.Hour
	defaultStartGracePeriod     = 5 * time.Minute
	defaultListLimit            = 50
	maxListLimit                = 200
	maxStreamCastMembers        = 4
)

const (
	schedulerActor                 = "stream-scheduler"
	reasonScheduledStartDue        = "scheduled_start_due"
	reasonScheduledEndReached      = "scheduled_end_reached"
	reasonPreparationTimeout       = "preparation_timeout"
	reasonReadyTimeout             = "ready_timeout"
	reasonEndingTimeout            = "ending_timeout"
	reasonEmergencyStop            = "emergency_stop"
	emergencyStopDefaultSource     = "operator"
	emergencyStopMetadataKey       = "emergency_stop"
	runtimeTerminationSucceeded    = "succeeded"
	runtimeTerminationFailed       = "failed"
	runtimeTerminationSkipped      = "skipped"
	schedulerMetadataSource        = "stream-service"
	schedulerMetadataKey           = "scheduler"
	schedulerMetadataTimeoutStatus = "timeout_status"
)

// DefaultExecutionProbeTimeout must exceed ai-connector AI_RUNTIME_PROBE_TIMEOUT
// (8s) so the probe classification reaches stream-service.
const DefaultExecutionProbeTimeout = 12 * time.Second

type Clock interface {
	Now() time.Time
}

type Options struct {
	Clock              Clock
	DefaultMaxDuration time.Duration
	StartGracePeriod   time.Duration
	// ExecutionUnreachableGrace bounds how long an unreachable Runtime keeps a
	// marked live stream closed to the owner business routes (default 2m).
	ExecutionUnreachableGrace time.Duration
	// ExecutionProber answers the end-time probe; nil fails closed.
	ExecutionProber       domain.ExecutionProber
	ExecutionProbeTimeout time.Duration
	DefaultListPageLimit  int
	// MediaGate is non-nil only when P0_MEDIA_JOIN_ENABLED is on. It makes
	// media readiness a precondition of READY and GoLive for Facebook P0.
	MediaGate domain.MediaGoLiveGate
	// CreditGate (LIVE_CREDIT_GOLIVE_GATE_ENABLED) refuses go-live BEFORE the Live is published when the tenant has
	// no usable Live Credit. Nil (the default) changes nothing: the credit check then happens only at the later
	// KOL start command, after the Live is already on the Page.
	CreditGate domain.LiveCreditGate
	// SupervisorEnabled (LIVENTO_FAILURE_SUPERVISOR_ENABLED, P0-FB-020) lets the runtime-failed
	// callback fail a READY P0 stream on dead evidence. Off, behavior is exactly as before.
	SupervisorEnabled bool
	// BusinessConvergenceEnabled (LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED, P0-FB-019 step 3) lets
	// ai-connector converge a P0 stream's business row onto its durable terminal record. Off, the
	// execution-terminal callback answers 503 and nothing else changes.
	BusinessConvergenceEnabled bool
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC()
}

type streamUsecase struct {
	repo      domain.StreamRepository
	publisher domain.EventPublisher
	engine    domain.StreamEngine
	clock     Clock
	options   Options
	goLiveMu  keyedMutex // P0-FB-010 F2 fallback lock, keyed tenant:session
}

type runtimeTerminationResult struct {
	Attempted bool
	Status    string
	Error     string
}

func NewStreamUsecase(repo domain.StreamRepository, publisher domain.EventPublisher, engine domain.StreamEngine, opts Options) domain.StreamUsecase {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.DefaultMaxDuration <= 0 {
		opts.DefaultMaxDuration = defaultMaxScheduledDuration
	}
	if opts.StartGracePeriod <= 0 {
		opts.StartGracePeriod = defaultStartGracePeriod
	}
	if opts.ExecutionUnreachableGrace <= 0 {
		opts.ExecutionUnreachableGrace = defaultExecutionUnreachableGrace
	}
	if opts.ExecutionProbeTimeout <= 0 {
		opts.ExecutionProbeTimeout = DefaultExecutionProbeTimeout
	}
	if opts.DefaultListPageLimit <= 0 {
		opts.DefaultListPageLimit = defaultListLimit
	}
	if publisher == nil {
		publisher = NoopPublisher{}
	}
	return &streamUsecase{
		repo:      repo,
		publisher: publisher,
		engine:    engine,
		clock:     opts.Clock,
		options:   opts,
	}
}

func (u *streamUsecase) CreateSession(ctx context.Context, tenantID, actorID string, req domain.CreateSessionRequest) (*domain.StreamSession, error) {
	now := u.clock.Now()
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if len(idempotencyKey) > 255 {
		return nil, fmt.Errorf("%w: Idempotency-Key supports at most 255 characters", domain.ErrValidation)
	}
	status := req.Status
	if status == "" {
		status = domain.StatusScheduled
	}
	if status != domain.StatusDraft && status != domain.StatusScheduled {
		return nil, fmt.Errorf("%w: create supports only draft or scheduled status", domain.ErrInvalidStatus)
	}

	platform := strings.TrimSpace(req.Platform)
	if platform == "" {
		platform = domain.PlatformTikTok
	}
	if platform != domain.PlatformFacebook && strings.TrimSpace(req.PlatformConnectionID) != "" {
		return nil, fmt.Errorf("%w: platform_connection_id is supported only for Facebook sessions", domain.ErrValidation)
	}

	autoStart := true
	if platform == domain.PlatformFacebook {
		// Provisioning a Facebook session is intentionally not a readiness or
		// launch action. Later Phase C work owns any supported start path.
		autoStart = false
	}
	if req.AutoStart != nil {
		autoStart = *req.AutoStart
	}
	if platform == domain.PlatformFacebook && autoStart {
		return nil, fmt.Errorf("%w: Facebook sessions cannot auto-start during provisioning", domain.ErrValidation)
	}

	session := &domain.StreamSession{
		ID:                   uuid.New().String(),
		TenantID:             strings.TrimSpace(tenantID),
		AIHostID:             strings.TrimSpace(req.AIHostID),
		AIHostConfigID:       strings.TrimSpace(req.AIHostConfigID),
		Title:                strings.TrimSpace(req.Title),
		Description:          strings.TrimSpace(req.Description),
		Platform:             platform,
		PlatformAccountID:    strings.TrimSpace(req.PlatformAccountID),
		PlatformConnectionID: strings.TrimSpace(req.PlatformConnectionID),
		Status:               status,
		AutoStart:            autoStart,
		Priority:             req.Priority,
		ScheduledStartAt:     req.ScheduledStartAt.UTC(),
		ScheduledEndAt:       normalizeTimePtr(req.ScheduledEndAt),
		Metadata:             canonicalSessionMetadata(platform, req.Metadata, strings.TrimSpace(req.PlatformConnectionID), strings.TrimSpace(req.PlatformAccountID)),
		CreatedBy:            strings.TrimSpace(actorID),
		UpdatedBy:            strings.TrimSpace(actorID),
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	castInput := req.Cast
	if len(castInput) == 0 {
		castInput = []domain.StreamCastMemberInput{{
			AIHostID:       session.AIHostID,
			AIHostConfigID: session.AIHostConfigID,
			Role:           domain.StreamCastRolePrimary,
			Position:       0,
		}}
	}
	cast, err := normalizeStreamCast(session, actorID, castInput, now)
	if err != nil {
		return nil, err
	}
	session.Cast = cast
	session.CreateIdempotencyKey = idempotencyKey
	if idempotencyKey != "" {
		requestHash, err := hashCreateSession(session)
		if err != nil {
			return nil, err
		}
		session.CreateRequestHash = requestHash
	}

	if err := u.validateSession(session, now, false); err != nil {
		return nil, err
	}
	if err := u.repo.CreateSession(ctx, session); err != nil {
		if errors.Is(err, domain.ErrIdempotencyReplay) {
			return session, nil
		}
		return nil, err
	}

	u.publish(ctx, domain.EventSessionCreated, session, actorID, "", nil)
	if session.Status == domain.StatusScheduled {
		u.publish(ctx, domain.EventSessionScheduled, session, actorID, "created_as_scheduled", nil)
	}
	return session, nil
}

func (u *streamUsecase) DuplicateSession(ctx context.Context, tenantID, sourceSessionID, actorID string, req domain.DuplicateSessionRequest) (*domain.StreamSession, error) {
	source, err := u.repo.GetSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(sourceSessionID))
	if err != nil {
		return nil, err
	}
	if source.Platform == domain.PlatformFacebook {
		// A copied Facebook project would have no verified destination. Requiring
		// the supported create path keeps the Page/connection relationship
		// authoritative instead of producing an unbound placeholder session.
		return nil, fmt.Errorf("%w: Facebook sessions must be provisioned with a verified connection and Page", domain.ErrValidation)
	}
	now := u.clock.Now()
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Bản sao " + strings.TrimSpace(source.Title)
	}
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if len(idempotencyKey) > 255 {
		return nil, fmt.Errorf("%w: Idempotency-Key supports at most 255 characters", domain.ErrValidation)
	}

	metadata := cloneMetadata(source.Metadata)
	if metadata == nil { // a source created without metadata has none to copy
		metadata = make(map[string]any, 2)
	}
	for _, unsafeKey := range []string{
		"broadcast_destination_ids", "destination_ids", "studio_setup_completed",
		"external_session_id", "egress_id", "egress_ids", "live_started_at",
		"runtime_session_id", "runtime_status",
	} {
		delete(metadata, unsafeKey)
	}
	metadata["source_project_id"] = source.ID
	metadata["studio_project_version"] = 1

	session := &domain.StreamSession{
		ID:             uuid.New().String(),
		TenantID:       strings.TrimSpace(tenantID),
		AIHostID:       source.AIHostID,
		AIHostConfigID: source.AIHostConfigID,
		Title:          title,
		Description:    source.Description,
		Platform:       source.Platform,
		// A duplicate is a reusable production draft, not permission to publish
		// through the source project's destination account.
		PlatformAccountID:    "",
		Status:               domain.StatusDraft,
		AutoStart:            false,
		Priority:             source.Priority,
		ScheduledStartAt:     now.Add(10 * time.Minute),
		Metadata:             metadata,
		CreatedBy:            strings.TrimSpace(actorID),
		UpdatedBy:            strings.TrimSpace(actorID),
		CreatedAt:            now,
		UpdatedAt:            now,
		CreateIdempotencyKey: idempotencyKey,
	}
	castInput := make([]domain.StreamCastMemberInput, 0, len(source.Cast))
	for _, member := range source.Cast {
		castInput = append(castInput, domain.StreamCastMemberInput{
			AIHostID: member.AIHostID, AIHostConfigID: member.AIHostConfigID,
			AvatarCatalogID: member.AvatarCatalogID, VoiceID: member.VoiceID,
			Role: member.Role, Position: member.Position,
		})
	}
	cast, err := normalizeStreamCast(session, actorID, castInput, now)
	if err != nil {
		return nil, err
	}
	session.Cast = cast
	if idempotencyKey != "" {
		// Duplicate idempotency represents the caller's semantic request, not
		// server-generated timestamps. Including ScheduledStartAt here would make
		// an otherwise identical retry conflict a few milliseconds later.
		session.CreateRequestHash = hashDuplicateSession(source.ID, title)
	}
	if err := u.validateSession(session, now, false); err != nil {
		return nil, err
	}
	if err := u.repo.DuplicateSession(ctx, source.ID, session); err != nil {
		if errors.Is(err, domain.ErrIdempotencyReplay) {
			return session, nil
		}
		return nil, err
	}
	u.publish(ctx, domain.EventSessionCreated, session, actorID, "project_duplicated", map[string]any{"source_project_id": source.ID})
	return session, nil
}

func hashDuplicateSession(sourceSessionID, title string) string {
	payload := struct {
		SourceSessionID string `json:"source_session_id"`
		Title           string `json:"title"`
	}{
		SourceSessionID: strings.TrimSpace(sourceSessionID),
		Title:           strings.TrimSpace(title),
	}
	encoded, _ := json.Marshal(payload)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func hashCreateSession(session *domain.StreamSession) (string, error) {
	type hashCastMember struct {
		AIHostID        string                `json:"ai_host_id"`
		AIHostConfigID  string                `json:"ai_host_config_id"`
		AvatarCatalogID string                `json:"avatar_catalog_id,omitempty"`
		VoiceID         string                `json:"voice_id,omitempty"`
		Role            domain.StreamCastRole `json:"role"`
		Position        int                   `json:"position"`
	}
	cast := make([]hashCastMember, 0, len(session.Cast))
	for _, member := range session.Cast {
		cast = append(cast, hashCastMember{
			AIHostID:        member.AIHostID,
			AIHostConfigID:  member.AIHostConfigID,
			AvatarCatalogID: member.AvatarCatalogID,
			VoiceID:         member.VoiceID,
			Role:            member.Role,
			Position:        member.Position,
		})
	}
	payload := struct {
		AIHostID             string              `json:"ai_host_id"`
		AIHostConfigID       string              `json:"ai_host_config_id"`
		Title                string              `json:"title"`
		Description          string              `json:"description"`
		Platform             string              `json:"platform"`
		PlatformAccountID    string              `json:"platform_account_id"`
		PlatformConnectionID string              `json:"platform_connection_id"`
		Status               domain.StreamStatus `json:"status"`
		AutoStart            bool                `json:"auto_start"`
		Priority             int                 `json:"priority"`
		ScheduledStartAt     time.Time           `json:"scheduled_start_at"`
		ScheduledEndAt       *time.Time          `json:"scheduled_end_at"`
		Metadata             map[string]any      `json:"metadata"`
		Cast                 []hashCastMember    `json:"cast"`
	}{
		AIHostID:             session.AIHostID,
		AIHostConfigID:       session.AIHostConfigID,
		Title:                session.Title,
		Description:          session.Description,
		Platform:             session.Platform,
		PlatformAccountID:    session.PlatformAccountID,
		PlatformConnectionID: session.PlatformConnectionID,
		Status:               session.Status,
		AutoStart:            session.AutoStart,
		Priority:             session.Priority,
		ScheduledStartAt:     session.ScheduledStartAt,
		ScheduledEndAt:       session.ScheduledEndAt,
		Metadata:             session.Metadata,
		Cast:                 cast,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("%w: create request must be JSON serializable", domain.ErrValidation)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalSessionMetadata(platform string, metadata map[string]any, connectionID, pageID string) map[string]any {
	canonical := cloneMetadata(metadata)
	if platform != domain.PlatformFacebook {
		return canonical
	}
	if canonical == nil {
		canonical = make(map[string]any)
	}

	// The request can select a connection, but cannot assert ownership or
	// readiness through arbitrary metadata. Those values are server-owned and
	// the connection/Page is checked again inside the persistence transaction.
	for _, key := range []string{
		"tenant_id", "platform_connection_id", "platform_account_id", "page_id",
		"runtime_ready", "media_ready", "viewer_ready", "runnable",
	} {
		delete(canonical, key)
	}
	canonical["facebook_provisioning"] = map[string]any{
		"connection_id": connectionID,
		"page_id":       pageID,
	}
	return canonical
}
