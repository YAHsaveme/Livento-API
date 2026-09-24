package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"log/slog"
	"strings"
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
}

type aiRuntimeControlUsecase struct {
	sessions domain.AIRuntimeSessionRepository
	avatars  domain.AIRuntimeAvatarRepository
	provider AIRuntimeProviderClient
	clock    func() time.Time
	observer RuntimeSessionObserver
	budget   *BudgetGuard
	logger   *slog.Logger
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
	if opts.Observer == nil {
		opts.Observer = NoopRuntimeSessionObserver{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &aiRuntimeControlUsecase{
		sessions: sessions,
		avatars:  avatars,
		provider: provider,
		clock:    opts.Clock,
		observer: opts.Observer,
		budget:   opts.BudgetGuard,
		logger:   opts.Logger,
	}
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
	switch strings.ToLower(strings.TrimSpace(binding.StreamStatus)) {
	case "preparing", "ready", "live", "paused":
	default:
		return nil, fmt.Errorf("%w: stream must be preparing, ready, live, or paused", domain.ErrAIRuntimeInvalidTransition)
	}

	isSandbox := true
	if req.IsSandbox != nil {
		isSandbox = *req.IsSandbox
	}
	cast := binding.Cast
	if len(cast) == 0 {
		cast = []domain.AIRuntimeCastMember{{
			AIHostID:       binding.AIHostID,
			AIHostConfigID: binding.AIHostConfigID,
			Role:           "primary",
			Position:       0,
		}}
	}
	memberSpecs, err := u.resolveRuntimeCast(ctx, tenantID, binding, cast, req.AvatarID)
	if err != nil {
		return nil, err
	}
	requestHash, err := hashRuntimeStartRequest(streamSessionID, isSandbox, memberSpecs)
	if err != nil {
		return nil, err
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
		},
	}
	if primarySpec.Avatar != nil {
		record.RuntimeAvatarMappingID = primarySpec.Avatar.ID
		record.RuntimeAvatarID = primarySpec.Avatar.RuntimeAvatarID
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

	budgetRequestID := "ai-runtime-session:" + record.ID
	if u.budget != nil {
		if _, err := u.budget.EvaluateRuntimeSession(
			ctx,
			tenantID,
			budgetRequestID,
			streamSessionID,
			runtimeSessionDurationSeconds(binding)*int64(len(memberSpecs)),
		); err != nil {
			u.markStartFailed(ctx, tenantID, streamSessionID, err)
			return nil, err
		}
	}

	startedMembers := make([]domain.AIRuntimeSessionMember, 0, len(memberSpecs))
	mediaSources := make([]domain.AIRuntimeMediaSource, 0, len(memberSpecs))
	for _, spec := range memberSpecs {
		avatarID := ""
		mappingID := ""
		if spec.Avatar != nil {
			avatarID = spec.Avatar.RuntimeAvatarID
			mappingID = spec.Avatar.ID
		}
		started, startErr := u.runtime().StartRuntimeSession(ctx, avatarID, isSandbox)
		if startErr != nil {
			u.compensateRuntimeMembers(startedMembers, streamSessionID)
			u.markStartFailed(ctx, tenantID, streamSessionID, startErr)
			u.releaseRuntimeBudget(ctx, tenantID, budgetRequestID, "ai_runtime_cast_start_failed")
			return nil, startErr
		}
		member := domain.AIRuntimeSessionMember{
			AIHostID: spec.Cast.AIHostID, AIHostConfigID: spec.Cast.AIHostConfigID,
			RuntimeAvatarMappingID: mappingID, RuntimeAvatarID: avatarID,
			RuntimeSessionID: started.SessionID, Role: spec.Cast.Role, Position: spec.Cast.Position,
			Mode: started.Mode, LiveKitURL: started.LiveKitURL,
		}
		startedMembers = append(startedMembers, member)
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
		MetadataPatch:    map[string]any{"runtime_members": startedMembers},
		StartedAt:        now,
	})
	if err != nil {
		u.compensateRuntimeMembers(startedMembers, streamSessionID)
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

func (u *aiRuntimeControlUsecase) GetSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	return u.sessions.GetRuntimeSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
}
