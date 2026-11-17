package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	maxRuntimeSayLength          = 2000
	maxRuntimeChatLength         = 1000
	maxRuntimeChatAuthorLength   = 128
	maxRuntimeProducts           = 100
	maxRuntimeCommentBatch       = 100
	maxRuntimeProductIDLength    = 128
	maxRuntimeProductNameLength  = 256
	maxRuntimeDescriptionLength  = 2000
	maxRuntimePromotionLength    = 500
	maxRuntimeVariantOptions     = 32
	maxRuntimeMaterialLength     = 256
	maxRuntimeShippingLength     = 500
	maxRuntimeWarrantyLength     = 500
	maxRuntimeReferenceURLLength = 2048
	maxRuntimeProductFeatures    = 32
	maxRuntimePersonaLength      = 1000
	maxRuntimeAvatarVoiceLength  = 128
)

type RuntimeSessionObserver interface {
	Start(session *domain.AIRuntimeSession)
	Stop(streamSessionID string)
}

type NoopRuntimeSessionObserver struct{}

func (NoopRuntimeSessionObserver) Start(*domain.AIRuntimeSession) {}

func (NoopRuntimeSessionObserver) Stop(string) {}

type AIRuntimeControlOptions struct {
	Clock       func() time.Time
	Observer    RuntimeSessionObserver
	BudgetGuard *BudgetGuard
	Logger      *slog.Logger
	// ExecutionEnding moves a P0 business stream to ending on Runtime ending
	// evidence after an applied End/Emergency End (C-RESCUE-CMD-001).
	ExecutionEnding StreamExecutionEndingNotifier
	// ExecutionFailed reports a Runtime-reported failed execution so stream-service
	// can fail the marked live stream through its system path.
	ExecutionFailed StreamRuntimeFailedNotifier
	// ExecutionProbeTimeout bounds the end-time probe read (default 8s).
	ExecutionProbeTimeout time.Duration
	// RequireLiveForFacebookP0 (P0_MEDIA_JOIN_ENABLED) makes autonomous start
	// for Facebook P0 wait for business status live (P0-FB-010, FLAG-010-3).
	RequireLiveForFacebookP0 bool
	// LeaseGate (LIVE_CREDIT_ENFORCEMENT) acquires the first Live Credit lease
	// before autonomous start. Nil (default) leaves start untouched.
	LeaseGate StartLeaseGate
	// AvatarCredentials (LIVENTO_BYOK_AVATAR_ENABLED) seals a workspace's own avatar-provider key for the Runtime. Nil (the
	// default) means BYOK avatars cannot start and no credential field is ever sent.
	AvatarCredentials AvatarCredentialSealer
	// PrepareGate (LIVE_CREDIT_ENFORCEMENT) checks the workspace has live minutes before a provider session is
	// started at prepare time. Nil (default) leaves prepare untouched. Nothing is charged.
	PrepareGate PrepareCreditGate
	// MaxUnbroadcastPrepares caps, per workspace and Vietnam calendar day, the prepares that started a provider session but never
	// went live. 0 disables the cap.
	MaxUnbroadcastPrepares int
}

// PrepareCreditGate says whether a workspace can afford to go live (usage-service go-live check).
type PrepareCreditGate interface {
	CanPrepare(ctx context.Context, tenantID string) error
}

// UnbroadcastPrepareCounter is implemented by the Postgres repository: provider sessions started since `since` for
// streams that never went live, leaving the stream being prepared out.
type UnbroadcastPrepareCounter interface {
	CountUnbroadcastPrepares(ctx context.Context, tenantID, excludeStreamSessionID string, since, inFlightSince time.Time) (int, error)
}

type aiRuntimeControlUsecase struct {
	sessions        domain.AIRuntimeSessionRepository
	avatars         domain.AIRuntimeAvatarRepository
	avatarCatalog   domain.AvatarCatalogRepository
	provider        AIRuntimeProviderClient
	clock           func() time.Time
	observer        RuntimeSessionObserver
	budget          *BudgetGuard
	logger          *slog.Logger
	executionEnding StreamExecutionEndingNotifier
	executionFailed StreamRuntimeFailedNotifier
	probeTimeout    time.Duration

	requireLiveFacebook bool
	leaseGate           StartLeaseGate
	credentials         AvatarCredentialSealer
	prepareGate         PrepareCreditGate
	maxUnbroadcast      int
	prepareMu           sync.Map // tenant id -> *sync.Mutex
}

func NewAIRuntimeControlUsecase(
	sessions domain.AIRuntimeSessionRepository,
	avatars domain.AIRuntimeAvatarRepository,
	provider AIRuntimeProviderClient,
	opts AIRuntimeControlOptions,
) domain.AIRuntimeControlUsecase {
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	probeTimeout := opts.ExecutionProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = DefaultExecutionProbeTimeout
	}
	if opts.Observer == nil {
		opts.Observer = NoopRuntimeSessionObserver{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	catalog, _ := avatars.(domain.AvatarCatalogRepository)
	return &aiRuntimeControlUsecase{
		sessions:        sessions,
		avatars:         avatars,
		avatarCatalog:   catalog,
		provider:        provider,
		clock:           opts.Clock,
		observer:        opts.Observer,
		budget:          opts.BudgetGuard,
		logger:          opts.Logger,
		executionEnding: opts.ExecutionEnding,
		executionFailed: opts.ExecutionFailed,
		probeTimeout:    probeTimeout,

		requireLiveFacebook: opts.RequireLiveForFacebookP0,
		leaseGate:           opts.LeaseGate,
		credentials:         opts.AvatarCredentials,
		prepareGate:         opts.PrepareGate,
		maxUnbroadcast:      opts.MaxUnbroadcastPrepares,
	}
}

// vietnamZone is Asia/Ho_Chi_Minh: fixed UTC+7, no DST, so no tzdata is needed in containers.
var vietnamZone = time.FixedZone("ICT", 7*60*60)

// vietnamDayStart is 00:00 of the Vietnam calendar day containing t, so "today" matches the customer's day.
func vietnamDayStart(t time.Time) time.Time {
	v := t.In(vietnamZone)
	return time.Date(v.Year(), v.Month(), v.Day(), 0, 0, 0, 0, vietnamZone)
}

// prepareInFlightWindow is how long a claim still `starting` is assumed to be in flight and keeps its capacity,
// across the Vietnam midnight too.
const prepareInFlightWindow = 30 * time.Minute

// lockPrepare serializes the cap check and the claim of one workspace, so concurrent prepares cannot all pass the
// count before any of them is visible in it. The returned unlock is idempotent. Off (no cap) it is a no-op.
// ponytail: in-process mutex, valid because ai-connector runs as ONE instance; with several instances take a
// pg_advisory_xact_lock(tenant) around the check + claim instead.
func (u *aiRuntimeControlUsecase) lockPrepare(tenantID string) func() {
	if u.maxUnbroadcast <= 0 {
		return func() {}
	}
	// ponytail: the per-tenant mutex map is never pruned; fine for a bounded tenant count, prune idle entries if it grows.
	m, _ := u.prepareMu.LoadOrStore(tenantID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	var once sync.Once
	return func() { once.Do(mu.Unlock) }
}

// checkPrepareAllowed runs before a prepare is persisted or any provider (avatar) session is started: the daily cap
// of prepares that never went live, then the live-minute balance. Both are off by default and charge nothing.
func (u *aiRuntimeControlUsecase) checkPrepareAllowed(ctx context.Context, tenantID, streamSessionID string) error {
	if counter, ok := u.sessions.(UnbroadcastPrepareCounter); ok && u.maxUnbroadcast > 0 {
		n, err := counter.CountUnbroadcastPrepares(ctx, tenantID, streamSessionID, vietnamDayStart(u.clock()), u.clock().Add(-prepareInFlightWindow))
		if err != nil {
			return err
		}
		if n >= u.maxUnbroadcast {
			return &domain.PrepareLimitError{Limit: u.maxUnbroadcast}
		}
	}
	if u.prepareGate != nil {
		return u.prepareGate.CanPrepare(ctx, tenantID)
	}
	return nil
}

func (u *aiRuntimeControlUsecase) Health(ctx context.Context) (*domain.AIRuntimeHealth, error) {
	health, err := u.runtime().Health(ctx)
	if err != nil {
		return nil, err
	}
	return &health, nil
}

func (u *aiRuntimeControlUsecase) Readiness(ctx context.Context) (*domain.AIRuntimeHealth, error) {
	health, err := u.runtime().Readiness(ctx)
	if err != nil {
		return nil, err
	}
	return &health, nil
}

func (u *aiRuntimeControlUsecase) StartSession(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
	actorID string,
	idempotencyKey string,
	req domain.StartAIRuntimeSessionRequest,
) (*domain.StartAIRuntimeSessionResponse, error) {
	tenantID = strings.TrimSpace(tenantID)
	streamSessionID = strings.TrimSpace(streamSessionID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if tenantID == "" || streamSessionID == "" {
		return nil, fmt.Errorf("%w: tenant_id and stream_session_id are required", domain.ErrValidation)
	}
	if idempotencyKey == "" {
		return nil, fmt.Errorf("%w: Idempotency-Key header is required", domain.ErrValidation)
	}
	if len(idempotencyKey) > 512 {
		return nil, fmt.Errorf("%w: Idempotency-Key exceeds 512 characters", domain.ErrValidation)
	}
	binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	if binding == nil {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	// Merchant execution identity is server-owned, even if a caller omits
	// the optional transport marker. Raw-catalog classification stays intact.
	if binding.CatalogPreparationMode == domain.CatalogPreparationModeMerchantPreparationRequired && req.ExecutionContract == "" {
		req.ExecutionContract = executioncontract.Version
	}
	p0Execution := req.ExecutionContract != ""
	// The per-session rescue marker (F1): set only for a Facebook P0 session
	// while the switch is on. Runtime, stream-service and the legacy-route
	// guards all read this one marker, never the live switch or a global.
	rescue := p0Execution && executioncontract.RescueCommandsEnabled() && strings.EqualFold(binding.Platform, "facebook")
	if p0Execution {
		if req.ExecutionContract != executioncontract.Version {
			return nil, fmt.Errorf("%w: unsupported execution contract", domain.ErrAIRuntimeInvalidTransition)
		}
		if err := u.requireP0Runtime(ctx); err != nil {
			return nil, err
		}
	}

	switch strings.ToLower(strings.TrimSpace(binding.StreamStatus)) {
	case "preparing", "ready", "live", "paused":
	default:
		return nil, fmt.Errorf("%w: stream must be preparing, ready, live, or paused", domain.ErrAIRuntimeInvalidTransition)
	}

	isSandbox := true
	if req.IsSandbox != nil {
		isSandbox = *req.IsSandbox
	}
	cast := bindingCast(binding)
	memberSpecs, err := u.resolveRuntimeCast(ctx, tenantID, binding, cast, req.AvatarID)
	if err != nil {
		return nil, err
	}
	requestHash, err := hashRuntimeStartRequest(streamSessionID, isSandbox, memberSpecs)
	if err != nil {
		return nil, err
	}
	if p0Execution {
		digest := sha256.Sum256([]byte(requestHash + ":" + executioncontract.Version))
		requestHash = hex.EncodeToString(digest[:])
	}
	primarySpec := memberSpecs[0]
	for _, spec := range memberSpecs {
		if spec.Cast.Role == "primary" {
			primarySpec = spec
			break
		}
	}
	record := &domain.AIRuntimeSession{
		TenantID:        tenantID,
		StreamSessionID: streamSessionID,
		AIHostID:        binding.AIHostID,
		AIHostConfigID:  binding.AIHostConfigID,
		IdempotencyKey:  idempotencyKey,
		RequestHash:     requestHash,
		Status:          domain.AIRuntimeSessionStatusStarting,
		CreatedBy:       strings.TrimSpace(actorID),
		Metadata: map[string]any{
			"is_sandbox":                 isSandbox,
			"estimated_duration_seconds": runtimeSessionDurationSeconds(binding),
			"estimated_provider_seconds": runtimeSessionDurationSeconds(binding) * int64(len(memberSpecs)),
			"cast":                       cast,
			"cast_size":                  len(cast),
			"host_identity_snapshot":     hostIdentitySnapshot(memberSpecs),
		},
	}
	// A catalog-pinned host starts without the legacy runtime avatar (see the start path), so it is not recorded either.
	if primarySpec.Avatar != nil && primarySpec.AvatarCatalog == nil {
		record.RuntimeAvatarMappingID = primarySpec.Avatar.ID
		record.RuntimeAvatarID = primarySpec.Avatar.RuntimeAvatarID
	}

	// A new prepare is checked BEFORE anything is written, so a denial leaves the stream retryable with the same
	// idempotency key. A retry of a failed start is checked right before it restarts (below); replays skip the check.
	unlock := u.lockPrepare(tenantID)
	defer unlock()
	existing, err := u.sessions.GetRuntimeSession(ctx, tenantID, streamSessionID)
	if err != nil && !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return nil, err
	}
	if existing == nil {
		if err := u.checkPrepareAllowed(ctx, tenantID, streamSessionID); err != nil {
			return nil, err
		}
	}

	claim, err := u.sessions.ClaimRuntimeSession(ctx, record)
	if err != nil {
		return nil, err
	}
	if claim.Conflict {
		return nil, domain.ErrAIRuntimeIdempotency
	}
	if claim.Session != nil {
		record = claim.Session
	}
	if !claim.Acquired {
		switch claim.Session.Status {
		case domain.AIRuntimeSessionStatusActive:
			if p0Execution && claim.Session.Metadata["execution_contract"] != executioncontract.Version {
				return nil, domain.ErrAIRuntimeIdempotency
			}
			sources, mediaErr := u.mintMediaSourcesForSession(ctx, claim.Session)
			if mediaErr != nil {
				return nil, mediaErr
			}
			response := &domain.StartAIRuntimeSessionResponse{Session: claim.Session, MediaSources: sources, Replayed: true}
			if primary := primaryMediaSource(sources); primary != nil {
				response.LiveKitClientToken = primary.Token
				if claim.Session.LiveKitURL == "" {
					claim.Session.LiveKitURL = primary.LiveKitURL
				}
			}
			return response, nil
		case domain.AIRuntimeSessionStatusStarting, domain.AIRuntimeSessionStatusStopping:
			return nil, domain.ErrAIRuntimeOperationPending
		case domain.AIRuntimeSessionStatusFailed:
			if p0Execution {
				return nil, domain.ErrAIRuntimeInvalidTransition
			}
			// The status read before the claim may be stale, so a restart is gated here, before it is written.
			if err := u.checkPrepareAllowed(ctx, tenantID, streamSessionID); err != nil {
				return nil, err
			}
			if _, markErr := u.sessions.MarkRuntimeSessionStatus(
				ctx,
				tenantID,
				streamSessionID,
				domain.AIRuntimeSessionStatusStarting,
				"",
				u.clock(),
			); markErr != nil {
				return nil, markErr
			}
			record = claim.Session
		default:
			return nil, domain.ErrAIRuntimeInvalidTransition
		}
	}

	unlock() // the claim is now visible to the cap count of other prepares

	// A workspace's own avatar needs its connection alive. Refuse before the budget and any provider call (a replay of an
	// already running session returned above and is unaffected).
	if verifyErr := u.verifyCastConnections(ctx, tenantID, memberSpecs); verifyErr != nil {
		u.markStartFailed(ctx, tenantID, streamSessionID, verifyErr)
		return nil, verifyErr
	}
	budgetRequestID := "ai-runtime-session:" + record.ID
	// The claimed row owns the identity. Replays/legacy retries never read a
	// newly edited host name. Validate before reserving money or starting media.
	hostNames, err := validatedHostSnapshot(record.Metadata["host_identity_snapshot"])
	if err != nil {
		u.markStartFailed(ctx, tenantID, streamSessionID, err)
		return nil, err
	}
	if u.budget != nil {
		decision, err := u.budget.EvaluateRuntimeSession(
			ctx,
			tenantID,
			budgetRequestID,
			streamSessionID,
			runtimeSessionDurationSeconds(binding)*int64(len(memberSpecs)),
		)
		if err != nil {
			u.markStartFailed(ctx, tenantID, streamSessionID, err)
			// Only release a confirmed denial. A timeout may hide an allowed,
			// committed decision; retries replay it and need its reservation intact.
			if decision != nil {
				u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_budget_start_rejected")
			}
			return nil, err
		}
	}

	startedMembers := make([]domain.AIRuntimeSessionMember, 0, len(memberSpecs))
	// R4-R2: the marker is what every Runtime member accepted, not what was asked.
	rescueAccepted := rescue
	mediaSources := make([]domain.AIRuntimeMediaSource, 0, len(memberSpecs))
	for _, spec := range memberSpecs {
		startCtx := context.WithValue(ctx, runtimeHostNameKey{}, hostNames[spec.Cast.AIHostID])
		avatarID := ""
		mappingID := ""
		// A catalog-linked host config is the authoritative per-session
		// provider identity. Do not also send the legacy Runtime avatar id,
		// whose allowlist/default semantics could override the catalog choice.
		if spec.Avatar != nil && spec.AvatarCatalog == nil {
			avatarID = spec.Avatar.RuntimeAvatarID
			mappingID = spec.Avatar.ID
		}
		var started AIRuntimeProviderSessionStart
		var startErr error
		catalogStart := catalogRuntimeStart(spec.AvatarCatalog)
		if catalogStart != nil && u.credentials != nil {
			catalogStart.CredentialSource = "platform"
			if spec.AvatarCatalog.ConnectionID != "" {
				// Sealed now, right before the call: the envelope is valid for 120 seconds.
				env, sealErr := u.credentials.SealForSession(ctx, tenantID, streamSessionID, spec.AvatarCatalog.ConnectionID, catalogStart.AvatarProvider)
				if sealErr != nil {
					u.compensateRuntimeMembers(startedMembers, streamSessionID)
					u.markStartFailed(ctx, tenantID, streamSessionID, sealErr)
					u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_avatar_connection_unavailable")
					return nil, sealErr
				}
				catalogStart.CredentialSource, catalogStart.CredentialEnvelope = "tenant", env
				catalogStart.CredentialSessionID, catalogStart.CredentialTenantID = streamSessionID, tenantID
			}
		}
		_, catalogCapable := u.runtime().(RuntimeAvatarCatalogStartClient)
		if spec.AvatarCatalog != nil && (catalogStart == nil || !catalogCapable) {
			// Falling back to the default avatar would silently show the wrong host (and skip the internal-token check).
			startErr = fmt.Errorf("%w: the host's catalog avatar cannot be started by this runtime", domain.ErrValidation)
		} else if p0Execution {
			starter := u.runtime().(interface {
				StartRuntimeExecution(context.Context, string, bool, executioncontract.Identity, bool) (AIRuntimeProviderSessionStart, error)
			})
			identity := executioncontract.Identity{TenantID: tenantID, BusinessSessionID: streamSessionID, Generation: record.ID}
			if catalogStarter, ok := u.runtime().(RuntimeAvatarCatalogStartClient); ok && catalogStart != nil {
				started, startErr = catalogStarter.StartRuntimeExecutionWithAvatarCatalog(startCtx, avatarID, isSandbox, identity, rescue, *catalogStart)
			} else {
				started, startErr = starter.StartRuntimeExecution(startCtx, avatarID, isSandbox, identity, rescue)
			}
		} else {
			if catalogStarter, ok := u.runtime().(RuntimeAvatarCatalogStartClient); ok && catalogStart != nil {
				started, startErr = catalogStarter.StartRuntimeSessionWithAvatarCatalog(ctx, avatarID, isSandbox, *catalogStart)
			} else {
				started, startErr = u.runtime().StartRuntimeSession(ctx, avatarID, isSandbox)
			}
		}
		if startErr != nil {
			u.compensateRuntimeMembers(startedMembers, streamSessionID)
			u.markStartFailed(ctx, tenantID, streamSessionID, startErr)
			u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_cast_start_failed")
			return nil, startErr
		}
		rescueAccepted = rescueAccepted && started.RescueCommands
		member := domain.AIRuntimeSessionMember{
			AIHostID: spec.Cast.AIHostID, AIHostConfigID: spec.Cast.AIHostConfigID,
			RuntimeAvatarMappingID: mappingID, RuntimeAvatarID: avatarID,
			RuntimeSessionID: started.SessionID, Role: spec.Cast.Role, Position: spec.Cast.Position,
			Mode: started.Mode, LiveKitURL: started.LiveKitURL,
		}
		startedMembers = append(startedMembers, member)
		if catalogStart != nil && !started.AvatarOverrideApplied {
			u.compensateRuntimeMembers(startedMembers, streamSessionID)
			overrideErr := fmt.Errorf("%w: the Runtime did not acknowledge the avatar override (is it up to date?)", domain.ErrValidation)
			u.markStartFailed(ctx, tenantID, streamSessionID, overrideErr)
			u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_cast_override_unacknowledged")
			return nil, overrideErr
		}
		source := domain.AIRuntimeMediaSource{
			AIHostID: member.AIHostID, Role: member.Role, Position: member.Position,
			Primary: member.Role == "primary", LiveKitURL: started.LiveKitURL,
			Token: started.LiveKitClientToken,
		}
		if source.Token == "" || source.LiveKitURL == "" {
			media, mediaErr := u.runtime().MintMediaToken(ctx, started.SessionID)
			if mediaErr != nil {
				u.compensateRuntimeMembers(startedMembers, streamSessionID)
				u.markStartFailed(ctx, tenantID, streamSessionID, mediaErr)
				u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_cast_media_failed")
				return nil, mediaErr
			}
			source.LiveKitURL = media.LiveKitURL
			source.Token = media.Token
		}
		mediaSources = append(mediaSources, source)
	}
	primaryMember := startedMembers[0]
	for _, member := range startedMembers {
		if member.Role == "primary" {
			primaryMember = member
			break
		}
	}
	now := u.clock()
	completed, err := u.sessions.CompleteRuntimeSessionStart(ctx, tenantID, streamSessionID, domain.AIRuntimeSessionStartCompletion{
		RuntimeSessionID: primaryMember.RuntimeSessionID,
		Mode:             primaryMember.Mode,
		LiveKitURL:       primaryMember.LiveKitURL,
		MetadataPatch: map[string]any{"runtime_members": startedMembers, "execution_contract": req.ExecutionContract, "execution_rescue": rescueAccepted, "execution_generation": func() string {
			if p0Execution {
				return record.ID
			}
			return ""
		}()},
		StartedAt: now,
	})
	if err != nil {
		u.compensateRuntimeMembers(startedMembers, streamSessionID)
		// Without this the row stays "starting" forever and every later start
		// or stop for the stream reports a pending operation.
		u.markStartFailed(ctx, tenantID, streamSessionID, err)
		u.releaseRuntimeBudget(context.Background(), tenantID, budgetRequestID, "ai_runtime_mapping_failed")
		return nil, err
	}

	u.observer.Start(completed)
	primaryToken := ""
	if primary := primaryMediaSource(mediaSources); primary != nil {
		primaryToken = primary.Token
	}
	return &domain.StartAIRuntimeSessionResponse{
		Session:            completed,
		LiveKitClientToken: primaryToken,
		MediaSources:       mediaSources,
	}, nil
}

// requireP0Runtime checks the Runtime can run a P0 execution: ready, advertising every capability the P0 flow
// needs, and reachable through the identity-carrying start transport.
func (u *aiRuntimeControlUsecase) requireP0Runtime(ctx context.Context) error {
	readiness, err := u.runtime().Readiness(ctx)
	if err != nil {
		return err
	}
	capabilities := executioncontract.Capabilities{Version: readiness.Capabilities.Version, Available: readiness.Capabilities.Available}
	if !readiness.OK || !capabilities.Supports("comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1") {
		return fmt.Errorf("%w: incompatible runtime capabilities", domain.ErrAIRuntimeUnavailable)
	}
	if _, ok := u.runtime().(interface {
		StartRuntimeExecution(context.Context, string, bool, executioncontract.Identity, bool) (AIRuntimeProviderSessionStart, error)
	}); !ok {
		return fmt.Errorf("%w: execution identity transport unavailable", domain.ErrAIRuntimeUnavailable)
	}
	return nil
}

// bindingCast is the stream's cast, or its single primary host when no cast rows exist.
func bindingCast(binding *domain.AIRuntimeStreamBinding) []domain.AIRuntimeCastMember {
	if len(binding.Cast) > 0 {
		return binding.Cast
	}
	return []domain.AIRuntimeCastMember{{
		HostName:       binding.HostName,
		AIHostID:       binding.AIHostID,
		AIHostConfigID: binding.AIHostConfigID,
		Role:           "primary",
		Position:       0,
	}}
}

// verifyCastConnections refuses a workspace's own avatar whose connection is not alive.
func (u *aiRuntimeControlUsecase) verifyCastConnections(ctx context.Context, tenantID string, specs []runtimeMemberStartSpec) error {
	for _, spec := range specs {
		if spec.AvatarCatalog == nil || spec.AvatarCatalog.ConnectionID == "" {
			continue
		}
		if u.credentials == nil {
			return domain.ErrAvatarConnectionUnavailable
		}
		if err := u.credentials.Verify(ctx, tenantID, spec.AvatarCatalog.ConnectionID); err != nil {
			return err
		}
	}
	return nil
}

func (u *aiRuntimeControlUsecase) GetSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	return u.sessions.GetRuntimeSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
}
