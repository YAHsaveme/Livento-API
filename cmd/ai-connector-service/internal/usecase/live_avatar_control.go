package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const defaultLiveAvatarMaxTextBytes = 5000

type LiveAvatarControlOptions struct {
	Enabled         bool
	Configured      bool
	SandboxDefault  bool
	SandboxAvatarID string
	DefaultAvatarID string
	MaxTextBytes    int
	Clock           func() time.Time
	Logger          *slog.Logger
	VoiceProfiles   domain.TTSVoiceProfileResolver
	// P0Sessions is the server-owned AI runtime mapping lookup. Speak and Chat
	// are rejected for a stream whose mapping carries the P0 execution contract
	// (P0-FB-015). Nil keeps the legacy behavior (tests, unwired instances).
	P0Sessions runtimeSessionReader
}

type liveAvatarControlUsecase struct {
	repo            domain.LiveAvatarSessionRepository
	provider        LiveAvatarProvider
	transport       LiveAvatarTransportManager
	pipeline        LiveAvatarSpeechPipeline
	enabled         bool
	configured      bool
	sandboxDefault  bool
	sandboxAvatarID string
	defaultAvatarID string
	maxTextBytes    int
	clock           func() time.Time
	logger          *slog.Logger
	voiceProfiles   domain.TTSVoiceProfileResolver
	p0Sessions      runtimeSessionReader
}

func NewLiveAvatarControlUsecase(
	repo domain.LiveAvatarSessionRepository,
	provider LiveAvatarProvider,
	transport LiveAvatarTransportManager,
	pipeline LiveAvatarSpeechPipeline,
	opts LiveAvatarControlOptions,
) domain.LiveAvatarControlUsecase {
	if opts.SandboxAvatarID == "" {
		opts.SandboxAvatarID = domain.LiveAvatarSandboxAvatarID
	}
	if opts.MaxTextBytes <= 0 {
		opts.MaxTextBytes = defaultLiveAvatarMaxTextBytes
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &liveAvatarControlUsecase{
		repo:            repo,
		provider:        provider,
		transport:       transport,
		pipeline:        pipeline,
		enabled:         opts.Enabled,
		configured:      opts.Configured && provider != nil && transport != nil,
		sandboxDefault:  opts.SandboxDefault,
		sandboxAvatarID: strings.TrimSpace(opts.SandboxAvatarID),
		defaultAvatarID: strings.TrimSpace(opts.DefaultAvatarID),
		maxTextBytes:    opts.MaxTextBytes,
		clock:           opts.Clock,
		logger:          opts.Logger,
		voiceProfiles:   opts.VoiceProfiles,
		p0Sessions:      opts.P0Sessions,
	}
}

func (u *liveAvatarControlUsecase) Health(context.Context) *domain.LiveAvatarHealth {
	llmConfigured := u.pipeline != nil && u.pipeline.LLMConfigured()
	ttsConfigured := u.pipeline != nil && u.pipeline.TTSConfigured()
	productionAvatarConfigured := u.defaultAvatarID != ""
	return &domain.LiveAvatarHealth{
		OK:                         u.enabled && u.configured && (u.sandboxDefault || productionAvatarConfigured),
		Enabled:                    u.enabled,
		Configured:                 u.configured,
		Mode:                       domain.LiveAvatarModeLite,
		SandboxDefault:             u.sandboxDefault,
		ProductionAvatarConfigured: productionAvatarConfigured,
		LLMConfigured:              llmConfigured,
		TTSConfigured:              ttsConfigured,
	}
}

func (u *liveAvatarControlUsecase) StartSession(
	ctx context.Context,
	tenantID, streamSessionID, actorID, idempotencyKey string,
	req domain.StartLiveAvatarSessionRequest,
) (*domain.StartLiveAvatarSessionResponse, error) {
	if err := u.ensureAvailable(); err != nil {
		return nil, err
	}
	tenantID = strings.TrimSpace(tenantID)
	streamSessionID = strings.TrimSpace(streamSessionID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if tenantID == "" || streamSessionID == "" {
		return nil, fmt.Errorf("%w: tenant_id and stream_session_id are required", domain.ErrValidation)
	}
	if idempotencyKey == "" || len(idempotencyKey) > 512 {
		return nil, fmt.Errorf("%w: a valid Idempotency-Key header is required", domain.ErrValidation)
	}
	binding, err := u.repo.GetLiveAvatarStreamBinding(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(binding.StreamStatus)) {
	case "preparing", "ready", "live", "paused":
	default:
		return nil, fmt.Errorf("%w: stream must be preparing, ready, live, or paused", domain.ErrLiveAvatarInvalidTransition)
	}

	isSandbox := u.sandboxDefault
	if req.IsSandbox != nil {
		isSandbox = *req.IsSandbox
	}
	avatarID := strings.TrimSpace(req.AvatarID)
	if isSandbox {
		if avatarID != "" && avatarID != u.sandboxAvatarID {
			return nil, fmt.Errorf("%w: Sandbox Mode only supports the provider sandbox avatar", domain.ErrValidation)
		}
		avatarID = u.sandboxAvatarID
	} else if avatarID == "" {
		avatarID = u.defaultAvatarID
	}
	if avatarID == "" {
		return nil, fmt.Errorf("%w: avatar_id is required outside Sandbox Mode", domain.ErrValidation)
	}
	quality := normalizeLiveAvatarQuality(req.Quality)
	encoding := normalizeLiveAvatarEncoding(req.Encoding)
	requestHash, err := hashLiveAvatarStart(streamSessionID, avatarID, isSandbox, quality, encoding)
	if err != nil {
		return nil, err
	}
	record := &domain.LiveAvatarSession{
		TenantID:         tenantID,
		StreamSessionID:  streamSessionID,
		AIHostID:         binding.AIHostID,
		AIHostConfigID:   binding.AIHostConfigID,
		ProviderAvatarID: avatarID,
		Mode:             domain.LiveAvatarModeLite,
		Transport:        domain.LiveAvatarTransportManagedLiveKit,
		IsSandbox:        isSandbox,
		IdempotencyKey:   idempotencyKey,
		RequestHash:      requestHash,
		Status:           domain.LiveAvatarSessionStatusStarting,
		ConnectionState:  domain.LiveAvatarConnectionConnecting,
		CreatedBy:        strings.TrimSpace(actorID),
		Metadata: map[string]any{
			"quality":  quality,
			"encoding": encoding,
		},
	}
	claim, err := u.repo.ClaimLiveAvatarSession(ctx, record)
	if err != nil {
		return nil, err
	}
	if claim.Conflict {
		return nil, domain.ErrLiveAvatarSessionConflict
	}
	if claim.Session != nil {
		record = claim.Session
	}
	if !claim.Acquired {
		switch record.Status {
		case domain.LiveAvatarSessionStatusActive:
			media, _ := u.transport.Media(tenantID, streamSessionID)
			return &domain.StartLiveAvatarSessionResponse{
				Session:  record,
				Media:    media,
				Replayed: true,
			}, nil
		case domain.LiveAvatarSessionStatusStarting, domain.LiveAvatarSessionStatusStopping:
			return nil, domain.ErrAIRuntimeOperationPending
		default:
			return nil, domain.ErrLiveAvatarInvalidTransition
		}
	}

	token, err := u.provider.CreateSessionToken(ctx, LiveAvatarProviderSessionRequest{
		AvatarID: avatarID,
		Sandbox:  isSandbox,
		Quality:  quality,
		Encoding: encoding,
	})
	if err != nil {
		u.markStartFailed(record, err)
		return nil, err
	}
	started, err := u.provider.StartSession(ctx, token)
	token = ""
	if err != nil {
		u.markStartFailed(record, err)
		return nil, err
	}
	transportStart := LiveAvatarTransportStart{
		WebSocketURL:       started.WebSocketURL,
		LiveKitURL:         started.LiveKitURL,
		LiveKitClientToken: started.LiveKitClientToken,
		MaxDurationSeconds: started.MaxDurationSeconds,
	}
	started.WebSocketURL = ""
	started.LiveKitAgentToken = ""
	started.LiveKitClientToken = ""
	if err := u.transport.Connect(ctx, LiveAvatarTransportRef{
		SessionID:       record.ID,
		TenantID:        tenantID,
		StreamSessionID: streamSessionID,
	}, transportStart); err != nil {
		u.compensateProvider(started.SessionID, "CLIENT_NETWORK_ERROR")
		u.markStartFailed(record, err)
		return nil, err
	}
	completed, err := u.repo.CompleteLiveAvatarSessionStart(
		ctx,
		tenantID,
		record.ID,
		domain.LiveAvatarSessionStartCompletion{
			ProviderSessionID: started.SessionID,
			StartedAt:         u.clock(),
		},
	)
	if err != nil {
		_ = u.transport.Close(tenantID, streamSessionID)
		u.compensateProvider(started.SessionID, "SERVER_ERROR")
		u.markStartFailed(record, err)
		return nil, err
	}
	media, err := u.transport.Media(tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	return &domain.StartLiveAvatarSessionResponse{
		Session: completed,
		Media:   media,
	}, nil
}

func (u *liveAvatarControlUsecase) GetSession(
	ctx context.Context,
	tenantID, streamSessionID string,
) (*domain.LiveAvatarSession, error) {
	return u.repo.GetLiveAvatarSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
}

func (u *liveAvatarControlUsecase) Media(
	ctx context.Context,
	tenantID, streamSessionID string,
) (*domain.LiveAvatarMediaToken, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session, err := u.repo.GetLiveAvatarSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
	if err != nil {
		return nil, err
	}
	if session.Status != domain.LiveAvatarSessionStatusActive {
		return nil, domain.ErrLiveAvatarInvalidTransition
	}
	return u.transport.Media(tenantID, streamSessionID)
}

func (u *liveAvatarControlUsecase) Speak(
	ctx context.Context,
	tenantID, streamSessionID string,
	req domain.LiveAvatarSpeakRequest,
) (*domain.LiveAvatarSpeechResult, error) {
	if err := rejectP0DirectInput(ctx, u.p0Sessions, u.logger, tenantID, streamSessionID, "live_avatar_speak"); err != nil {
		return nil, err
	}
	text, err := u.validateText(req.Text)
	if err != nil {
		return nil, err
	}
	if u.pipeline == nil || !u.pipeline.TTSConfigured() {
		return nil, fmt.Errorf("%w: custom TTS is not configured", domain.ErrLiveAvatarNotConfigured)
	}
	if err := u.requireActive(ctx, tenantID, streamSessionID); err != nil {
		return nil, err
	}
	providerVoiceProfileID, err := u.resolveTTSVoiceProfile(ctx, tenantID, req.VoiceProfileID)
	if err != nil {
		return nil, err
	}
	pcm, err := u.pipeline.Synthesize(ctx, LiveAvatarSynthesisRequest{
		TenantID:               strings.TrimSpace(tenantID),
		StreamSessionID:        strings.TrimSpace(streamSessionID),
		ProviderVoiceProfileID: providerVoiceProfileID,
		Text:                   text,
	})
	if err != nil {
		return nil, err
	}
	eventID, err := u.transport.Speak(ctx, tenantID, streamSessionID, pcm)
	if err != nil {
		return nil, err
	}
	return &domain.LiveAvatarSpeechResult{Accepted: true, EventID: eventID}, nil
}

func (u *liveAvatarControlUsecase) Chat(
	ctx context.Context,
	tenantID, streamSessionID string,
	req domain.LiveAvatarChatRequest,
) (*domain.LiveAvatarSpeechResult, error) {
	if err := rejectP0DirectInput(ctx, u.p0Sessions, u.logger, tenantID, streamSessionID, "live_avatar_chat"); err != nil {
		return nil, err
	}
	message, err := u.validateText(req.Message)
	if err != nil {
		return nil, err
	}
	if u.pipeline == nil || !u.pipeline.LLMConfigured() || !u.pipeline.TTSConfigured() {
		return nil, fmt.Errorf("%w: custom LLM and TTS are required for chat", domain.ErrLiveAvatarNotConfigured)
	}
	if err := u.requireActive(ctx, tenantID, streamSessionID); err != nil {
		return nil, err
	}
	providerVoiceProfileID, err := u.resolveTTSVoiceProfile(ctx, tenantID, req.VoiceProfileID)
	if err != nil {
		return nil, err
	}
	reply, err := u.pipeline.GenerateReply(ctx, message)
	if err != nil {
		return nil, err
	}
	pcm, err := u.pipeline.Synthesize(ctx, LiveAvatarSynthesisRequest{
		TenantID:               strings.TrimSpace(tenantID),
		StreamSessionID:        strings.TrimSpace(streamSessionID),
		ProviderVoiceProfileID: providerVoiceProfileID,
		Text:                   reply,
	})
	if err != nil {
		return nil, err
	}
	eventID, err := u.transport.Speak(ctx, tenantID, streamSessionID, pcm)
	if err != nil {
		return nil, err
	}
	return &domain.LiveAvatarSpeechResult{
		Accepted: true,
		EventID:  eventID,
		Reply:    reply,
	}, nil
}

func (u *liveAvatarControlUsecase) resolveTTSVoiceProfile(
	ctx context.Context,
	tenantID, profileID string,
) (string, error) {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return "", nil
	}
	if _, err := uuid.Parse(profileID); err != nil {
		return "", fmt.Errorf("%w: voice_profile_id must be a UUID", domain.ErrValidation)
	}
	if u.voiceProfiles == nil {
		return "", domain.ErrTTSVoiceProviderUnavailable
	}
	profile, err := u.voiceProfiles.GetTTSVoiceProfile(ctx, strings.TrimSpace(tenantID), profileID)
	if err != nil {
		return "", err
	}
	if profile == nil || profile.Provider != domain.TTSVoiceProviderAIRuntimeV1 ||
		profile.Status != domain.TTSVoiceProfileStatusActive || strings.TrimSpace(profile.ProviderProfileID) == "" {
		return "", domain.ErrTTSVoiceProfileNotFound
	}
	return strings.TrimSpace(profile.ProviderProfileID), nil
}

func (u *liveAvatarControlUsecase) StartListening(ctx context.Context, tenantID, streamSessionID string) error {
	return u.command(ctx, tenantID, streamSessionID, "agent.start_listening")
}

func (u *liveAvatarControlUsecase) StopListening(ctx context.Context, tenantID, streamSessionID string) error {
	return u.command(ctx, tenantID, streamSessionID, "agent.stop_listening")
}

func (u *liveAvatarControlUsecase) Interrupt(ctx context.Context, tenantID, streamSessionID string) error {
	return u.command(ctx, tenantID, streamSessionID, "agent.interrupt")
}

func (u *liveAvatarControlUsecase) Stop(
	ctx context.Context,
	tenantID, streamSessionID string,
) (*domain.LiveAvatarSession, error) {
	session, err := u.repo.GetLiveAvatarSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
	if err != nil {
		return nil, err
	}
	switch session.Status {
	case domain.LiveAvatarSessionStatusStopped:
		return session, nil
	case domain.LiveAvatarSessionStatusActive:
	default:
		return nil, domain.ErrLiveAvatarInvalidTransition
	}
	stopping, err := u.repo.MarkLiveAvatarSessionStatus(
		ctx,
		session.TenantID,
		session.ID,
		domain.LiveAvatarSessionStatusStopping,
		domain.LiveAvatarConnectionClosing,
		"",
		u.clock(),
	)
	if err != nil {
		return nil, err
	}
	if err := u.provider.StopSession(ctx, session.ProviderSessionID, "USER_CLOSED"); err != nil {
		_, _ = u.repo.MarkLiveAvatarSessionStatus(
			context.Background(),
			session.TenantID,
			session.ID,
			domain.LiveAvatarSessionStatusFailed,
			domain.LiveAvatarConnectionFailed,
			sanitizeLiveAvatarError(err),
			u.clock(),
		)
		return nil, err
	}
	_ = u.transport.Close(session.TenantID, session.StreamSessionID)
	stopped, err := u.repo.MarkLiveAvatarSessionStatus(
		ctx,
		session.TenantID,
		session.ID,
		domain.LiveAvatarSessionStatusStopped,
		domain.LiveAvatarConnectionClosed,
		"",
		u.clock(),
	)
	if err != nil {
		return stopping, err
	}
	return stopped, nil
}

func (u *liveAvatarControlUsecase) command(
	ctx context.Context,
	tenantID, streamSessionID, eventType string,
) error {
	if err := u.requireActive(ctx, tenantID, streamSessionID); err != nil {
		return err
	}
	_, err := u.transport.Command(ctx, tenantID, streamSessionID, eventType)
	return err
}

func (u *liveAvatarControlUsecase) requireActive(
	ctx context.Context,
	tenantID, streamSessionID string,
) error {
	session, err := u.repo.GetLiveAvatarSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
	if err != nil {
		return err
	}
	if session.Status != domain.LiveAvatarSessionStatusActive ||
		session.ConnectionState != domain.LiveAvatarConnectionConnected {
		return domain.ErrLiveAvatarInvalidTransition
	}
	return nil
}

func (u *liveAvatarControlUsecase) validateText(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > u.maxTextBytes {
		return "", fmt.Errorf("%w: text must contain 1-%d bytes", domain.ErrValidation, u.maxTextBytes)
	}
	return value, nil
}

func (u *liveAvatarControlUsecase) ensureAvailable() error {
	if !u.enabled {
		return domain.ErrLiveAvatarDisabled
	}
	if !u.configured {
		return domain.ErrLiveAvatarNotConfigured
	}
	return nil
}

func (u *liveAvatarControlUsecase) markStartFailed(session *domain.LiveAvatarSession, cause error) {
	if session == nil || session.ID == "" {
		return
	}
	_, err := u.repo.MarkLiveAvatarSessionStatus(
		context.Background(),
		session.TenantID,
		session.ID,
		domain.LiveAvatarSessionStatusFailed,
		domain.LiveAvatarConnectionFailed,
		sanitizeLiveAvatarError(cause),
		u.clock(),
	)
	if err != nil && !errors.Is(err, domain.ErrLiveAvatarInvalidTransition) {
		u.logger.Error("failed to record LiveAvatar start failure",
			"session_id", session.ID,
			"error", err,
		)
	}
}

func (u *liveAvatarControlUsecase) compensateProvider(providerSessionID, reason string) {
	compensationCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := u.provider.StopSession(compensationCtx, providerSessionID, reason); err != nil {
		u.logger.Error("failed to compensate orphaned LiveAvatar session",
			"provider_session_id", providerSessionID,
			"error", sanitizeLiveAvatarError(err),
		)
	}
}

type RepositoryLiveAvatarTransportObserver struct {
	Repo   domain.LiveAvatarSessionRepository
	Logger *slog.Logger
}

func (o RepositoryLiveAvatarTransportObserver) OnLiveAvatarTransportEvent(
	ctx context.Context,
	event LiveAvatarTransportEvent,
) {
	if o.Repo == nil {
		return
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if err := o.Repo.UpdateLiveAvatarSessionEvent(
		ctx,
		event.TenantID,
		event.SessionID,
		event.Type,
		event.ConnectionState,
		event.OccurredAt,
	); err != nil && !errors.Is(err, domain.ErrLiveAvatarSessionNotFound) {
		o.Logger.Warn("failed to project LiveAvatar transport event",
			"session_id", event.SessionID,
			"event_type", event.Type,
			"error", err,
		)
	}
}

func hashLiveAvatarStart(
	streamSessionID, avatarID string,
	isSandbox bool,
	quality, encoding string,
) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"stream_session_id": strings.TrimSpace(streamSessionID),
		"avatar_id":         strings.TrimSpace(avatarID),
		"is_sandbox":        isSandbox,
		"quality":           quality,
		"encoding":          encoding,
	})
	if err != nil {
		return "", fmt.Errorf("hash LiveAvatar start request: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func sanitizeLiveAvatarError(err error) string {
	if err == nil {
		return ""
	}
	var providerErr *LiveAvatarProviderError
	if errors.As(err, &providerErr) {
		return fmt.Sprintf("LiveAvatar provider returned HTTP %d", providerErr.StatusCode)
	}
	message := strings.TrimSpace(err.Error())
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}
