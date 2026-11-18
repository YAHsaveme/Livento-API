package usecase

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/ttlflight"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	storagepkg "github.com/livento/livento/pkg/storage"
	"strings"
	"time"
)

const (
	defaultLiveKitEmptyTimeout     = 10 * 60
	defaultLiveKitDepartureTimeout = 2 * 60
	defaultLiveKitMaxParticipants  = 50
	defaultLiveKitTokenTTL         = time.Hour
	maxLiveKitTokenTTL             = time.Hour
)

type liveKitRuntimeClient interface {
	Host() string
	EnsureRoom(context.Context, liventoLiveKit.RoomOptions) (*lkproto.Room, error)
	GenerateToken(liventoLiveKit.TokenRequest) (string, error)
	StartRoomCompositeEgress(context.Context, liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error)
	ListEgress(context.Context, liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error)
	StopEgress(context.Context, string) (*lkproto.EgressInfo, error)
	UpdateStream(context.Context, liventoLiveKit.UpdateStreamOptions) (*lkproto.EgressInfo, error)
}

type LiveKitRuntimeOptions struct {
	Clock                     Clock
	RoomResolver              domain.LiveKitRoomResolver
	MediaSourceResolver       domain.AIRuntimeMediaSourceResolver
	DestinationResolver       domain.BroadcastDestinationResolver
	AllowDirectOutputSecrets  bool
	RecordingStorage          *domain.LiveKitStorageOptions
	Assets                    domain.SessionAssetRepository
	LayoutStorage             storagepkg.Client
	StudioLayoutBaseURL       string
	StudioLayoutSigningSecret string
	// Order-code overlay (default off): see overlayApplies.
	StudioOverlayEnabled         bool
	StudioOverlayTenantAllowlist []string
	OverlayResolver              domain.AIRuntimeOverlayResolver
	// AvatarChroma (optional): green-screen key of the session's lone avatar, see studioChromaKey.
	AvatarChroma domain.AvatarChromaResolver
	// P0-FB-010: sessions classified Facebook P0 accept egress only from the
	// server-orchestrated media join, and only to the session's own binding.
	P0Sessions  p0SessionChecker
	MediaBinder MediaPlatformClient
	P0Profile   P0EgressProfile
}

type liveKitRuntimeUsecase struct {
	sessions                  domain.StreamRepository
	client                    liveKitRuntimeClient
	roomResolver              domain.LiveKitRoomResolver
	mediaSourceResolver       domain.AIRuntimeMediaSourceResolver
	destinationResolver       domain.BroadcastDestinationResolver
	clock                     Clock
	allowDirectOutputSecrets  bool
	recordingStorage          *domain.LiveKitStorageOptions
	assets                    domain.SessionAssetRepository
	layoutStorage             storagepkg.Client
	studioLayoutBaseURL       string
	studioLayoutSigningSecret []byte
	studioOverlayEnabled      bool
	overlayTenantAllowlist    map[string]struct{}
	overlayResolver           domain.AIRuntimeOverlayResolver
	overlayCache              *ttlflight.Group[domain.StudioOverlayState]
	avatarChroma              domain.AvatarChromaResolver
	afterStartRecheck         func() // test hook: runs after the post-start session re-check
	p0Sessions                p0SessionChecker
	mediaBinder               MediaPlatformClient
	p0Profile                 P0EgressProfile
}

func NewLiveKitRuntimeUsecase(sessions domain.StreamRepository, client liveKitRuntimeClient, opts LiveKitRuntimeOptions) domain.LiveKitRuntimeUsecase {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	return &liveKitRuntimeUsecase{
		sessions:                  sessions,
		client:                    client,
		clock:                     opts.Clock,
		roomResolver:              opts.RoomResolver,
		mediaSourceResolver:       opts.MediaSourceResolver,
		destinationResolver:       opts.DestinationResolver,
		allowDirectOutputSecrets:  opts.AllowDirectOutputSecrets,
		recordingStorage:          opts.RecordingStorage,
		assets:                    opts.Assets,
		layoutStorage:             opts.LayoutStorage,
		studioLayoutBaseURL:       strings.TrimSpace(opts.StudioLayoutBaseURL),
		studioLayoutSigningSecret: []byte(strings.TrimSpace(opts.StudioLayoutSigningSecret)),
		studioOverlayEnabled:      opts.StudioOverlayEnabled,
		overlayTenantAllowlist:    overlayAllowlist(opts.StudioOverlayTenantAllowlist),
		overlayResolver:           opts.OverlayResolver,
		overlayCache:              newOverlayCache(),
		avatarChroma:              opts.AvatarChroma,
		p0Sessions:                opts.P0Sessions,
		mediaBinder:               opts.MediaBinder,
		p0Profile:                 opts.P0Profile.withDefaults(),
	}
}

func (u *liveKitRuntimeUsecase) EnsureRoom(ctx context.Context, tenantID, sessionID, _ string, req domain.LiveKitRoomRequest) (*domain.LiveKitRoomResponse, error) {
	session, err := u.loadRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	roomName, err := u.roomName(ctx, session)
	if err != nil {
		return nil, err
	}
	metadata, err := marshalRuntimeMetadata(session, req.Metadata)
	if err != nil {
		return nil, err
	}

	options := liventoLiveKit.RoomOptions{
		Name:             roomName,
		RoomPreset:       req.RoomPreset,
		EmptyTimeout:     defaultUint32(req.EmptyTimeoutSeconds, defaultLiveKitEmptyTimeout),
		DepartureTimeout: defaultUint32(req.DepartureTimeoutSeconds, defaultLiveKitDepartureTimeout),
		MaxParticipants:  defaultUint32(req.MaxParticipants, defaultLiveKitMaxParticipants),
		Metadata:         metadata,
		Tags:             runtimeRoomTags(session, req.Tags),
		MinPlayoutDelay:  req.MinPlayoutDelayMs,
		MaxPlayoutDelay:  req.MaxPlayoutDelayMs,
		SyncStreams:      req.SyncStreams,
		ReplayEnabled:    req.ReplayEnabled,
	}

	room, err := u.runtimeClient().EnsureRoom(ctx, options)
	if err != nil {
		return nil, err
	}
	return mapLiveKitRoom(u.runtimeClient().Host(), room, req.Tags), nil
}

func (u *liveKitRuntimeUsecase) CreateToken(ctx context.Context, tenantID, sessionID, actorID string, req domain.LiveKitTokenRequest) (*domain.LiveKitTokenResponse, error) {
	session, err := u.loadRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	role := normalizeLiveKitRole(req.Role)
	identity := strings.TrimSpace(req.Identity)
	if identity == "" {
		identity = defaultTokenIdentity(role, session, actorID)
	}

	validFor := time.Duration(req.ValidForSeconds) * time.Second
	if validFor <= 0 {
		validFor = defaultLiveKitTokenTTL
	} else if validFor > maxLiveKitTokenTTL {
		validFor = maxLiveKitTokenTTL
	}
	metadata, err := marshalTokenMetadata(session, role, req.Metadata)
	if err != nil {
		return nil, err
	}

	roomName, err := u.roomName(ctx, session)
	if err != nil {
		return nil, err
	}
	tokenReq := liventoLiveKit.TokenRequest{
		Identity:             identity,
		Name:                 req.Name,
		RoomName:             roomName,
		Metadata:             metadata,
		Attributes:           tokenAttributes(session, role, req.Attributes),
		ValidFor:             validFor,
		CanPublish:           defaultBool(req.CanPublish, canPublishForRole(role)),
		CanSubscribe:         defaultBool(req.CanSubscribe, true),
		CanPublishData:       defaultBool(req.CanPublishData, canPublishDataForRole(role)),
		CanPublishSources:    req.CanPublishSources,
		CanUpdateOwnMetadata: defaultBool(req.CanUpdateOwnMetadata, role != domain.LiveKitRoleViewer),
		CanSubscribeMetrics:  defaultBool(req.CanSubscribeMetrics, role == domain.LiveKitRoleOperator),
		IsAdmin:              role == domain.LiveKitRoleHost || role == domain.LiveKitRoleOperator,
		IsRecorder:           role == domain.LiveKitRoleRecorder,
		IsAgent:              role == domain.LiveKitRoleAgent || role == domain.LiveKitRoleAIHost,
		RoomRecord:           defaultBool(req.RoomRecord, role == domain.LiveKitRoleRecorder || role == domain.LiveKitRoleOperator),
		IngressAdmin:         defaultBool(req.IngressAdmin, role == domain.LiveKitRoleOperator),
	}

	token, err := u.runtimeClient().GenerateToken(tokenReq)
	if err != nil {
		return nil, err
	}
	return &domain.LiveKitTokenResponse{
		Host:      u.runtimeClient().Host(),
		RoomName:  tokenReq.RoomName,
		Identity:  identity,
		Name:      strings.TrimSpace(req.Name),
		Role:      role,
		Token:     token,
		ExpiresAt: u.clock.Now().Add(validFor),
	}, nil
}

func (u *liveKitRuntimeUsecase) StartEgress(ctx context.Context, tenantID, sessionID, actorID string, req domain.LiveKitStartEgressRequest) (*domain.LiveKitEgressInfo, error) {
	return u.startEgress(ctx, tenantID, sessionID, actorID, req, nil)
}

func (u *liveKitRuntimeUsecase) startEgress(ctx context.Context, tenantID, sessionID, actorID string, req domain.LiveKitStartEgressRequest, p0 *p0EgressCall) (*domain.LiveKitEgressInfo, error) {
	operation := func() (*domain.LiveKitEgressInfo, error) {
		return u.startEgressLocked(ctx, tenantID, sessionID, actorID, req, p0)
	}
	if locker, ok := u.sessions.(domain.LiveKitEgressStartLocker); ok {
		return locker.WithEgressStartLock(ctx, tenantID, sessionID, operation)
	}
	// Local development and in-memory tests still receive process-local
	// protection. Production uses the PostgreSQL advisory lock above.
	defer localEgressLocks.lock(tenantID + ":" + sessionID)()
	return operation()
}

func (u *liveKitRuntimeUsecase) startEgressLocked(ctx context.Context, tenantID, sessionID, actorID string, req domain.LiveKitStartEgressRequest, p0 *p0EgressCall) (*domain.LiveKitEgressInfo, error) {
	session, err := u.loadRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if !egressAllowed(session.Status) {
		return nil, fmt.Errorf("%w: egress can start only when session is preparing, ready, live, or paused", domain.ErrInvalidStatusTransition)
	}
	if err := u.enforceP0Egress(ctx, session, req, p0); err != nil {
		return nil, err
	}
	if !u.allowDirectOutputSecrets && containsDirectOutputSecrets(req) {
		return nil, domain.ErrDirectOutputSecretsDisabled
	}
	if strings.TrimSpace(req.CustomBaseURL) != "" {
		return nil, fmt.Errorf("%w: custom_base_url is managed by Livento", domain.ErrValidation)
	}
	var recordingArtifact *domain.GenerationArtifact
	if req.FileOutput != nil && req.FileOutput.Storage == nil {
		if u.recordingStorage == nil || u.assets == nil {
			return nil, domain.ErrRecordingStorageUnavailable
		}
		artifactID := uuid.NewString()
		storageKey := fmt.Sprintf("recordings/%s/%s/%s.mp4", session.TenantID, session.ID, artifactID)
		fileOutput := *req.FileOutput
		fileOutput.FileType = "MP4"
		fileOutput.Filepath = storageKey
		fileOutput.Storage = u.recordingStorage
		req.FileOutput = &fileOutput
		recordingArtifact = &domain.GenerationArtifact{
			ID: artifactID, TenantID: session.TenantID, Type: domain.ArtifactTypeVideo,
			StorageKey: storageKey, URL: "recording://managed/" + artifactID,
			Format: "mp4", Status: domain.ArtifactStatusPending, CreatedAt: u.clock.Now(),
			Metadata: map[string]any{
				"source": "livekit_recording", "stream_session_id": session.ID,
				"created_by": strings.TrimSpace(actorID), "file_name": session.Title + " - bản ghi.mp4",
			},
		}
	}
	destinationURLs, err := u.resolveDestinationURLs(ctx, tenantID, req.DestinationIDs)
	if err != nil {
		return nil, err
	}

	roomName, err := u.roomName(ctx, session)
	if err != nil {
		return nil, err
	}
	wantedOutputs := egressOutputModes{
		stream:  len(destinationURLs) > 0 || len(req.RTMPURLs) > 0 || hasRequestedStreamOutput(req.StreamOutputs),
		file:    req.FileOutput != nil,
		segment: req.SegmentOutput != nil,
		image:   req.ImageOutput != nil,
	}
	existing, err := u.findCompatibleActiveEgress(ctx, roomName, wantedOutputs, req.AudioOnly, req.VideoOnly)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		response := mapLiveKitEgress(existing)
		// Fatal on failure: an egress without a row could outlive the session.
		if err := u.recordEgress(ctx, tenantID, sessionID, response.EgressID, roomName); err != nil {
			return nil, err
		}
		if err := u.registerRecordingArtifact(ctx, session, response, recordingArtifact, existing); err != nil {
			return nil, fmt.Errorf("register recording artifact: %w", err)
		}
		return response, nil
	}
	customBaseURL := ""
	if p0 == nil {
		customBaseURL, err = u.managedStudioLayoutURL(ctx, session)
		if err != nil {
			return nil, err
		}
	}
	// Order-code overlay, green-screen avatar, the owner's avatar / order-tag placement and the owner's background/overlay
	// assets: the custom layout page is the only place the card or the assets can be drawn, placed or the background keyed
	// out. All are optional, so any failure to prepare it keeps the default grid instead of failing the live. (A P0 session
	// skips the managed layout above, so it only reaches the page here.)
	overlayLayout := false
	if customBaseURL == "" && (u.overlayLayoutApplies(ctx, session) || u.studioChromaKey(ctx, session) != "" || hasStudioLayout(session.Metadata) || (p0 != nil && (u.studioOverlayEnabled || u.hasCompositionAssets(ctx, session)))) {
		if overlayURL, overlayErr := u.buildStudioLayoutURL(ctx, session, studioLayoutTokenTTL, true); overlayErr == nil && overlayURL != "" {
			customBaseURL, overlayLayout = overlayURL, true
		}
	}
	options := liventoLiveKit.EgressOptions{
		RoomName:      roomName,
		Layout:        defaultLiveKitString(req.Layout, "grid"),
		CustomBaseURL: customBaseURL,
		AudioOnly:     req.AudioOnly,
		VideoOnly:     req.VideoOnly,
		StreamOutputs: mapStreamOutputs(req.StreamOutputs, append(destinationURLs, req.RTMPURLs...)),
		FileOutput:    mapFileOutput(req.FileOutput),
		SegmentOutput: mapSegmentOutput(req.SegmentOutput),
		ImageOutput:   mapImageOutput(req.ImageOutput),
	}
	options.EncodingPreset, options.VideoWidth, options.VideoHeight = studioEgressEncoding(studioCanvasFormat(session.Metadata))
	if p0 != nil {
		u.p0Profile.apply(&options, studioCanvasFormat(session.Metadata))
	}

	// Intent row BEFORE LiveKit is called, under the lock: whatever happens next (crash, lost
	// response, cancelled context) the cleanup and the reconciler know an egress may exist.
	intent, err := u.recordIntent(ctx, tenantID, sessionID, roomName)
	if err != nil {
		return nil, err
	}
	info, err := u.runtimeClient().StartRoomCompositeEgress(ctx, options)
	if err != nil && overlayLayout && egressStartDefinitelyFailed(err) {
		// LiveKit rejected the custom layout: start the same egress on the default grid. An ambiguous failure
		// (timeout, lost response) is NOT retried here, since an egress may already exist.
		options.CustomBaseURL = ""
		info, err = u.runtimeClient().StartRoomCompositeEgress(ctx, options)
	}
	if err != nil {
		// LiveKit can accept an operation even when the response is lost. Re-read
		// the room under the same distributed lock before allowing a retry.
		if recovered, lookupErr := u.findCompatibleActiveEgress(ctx, roomName, wantedOutputs, req.AudioOnly, req.VideoOnly); lookupErr == nil && recovered != nil {
			response := mapLiveKitEgress(recovered)
			if recErr := u.recordOrStop(ctx, tenantID, sessionID, response.EgressID, roomName); recErr != nil {
				return nil, recErr
			}
			u.resolveIntent(ctx, tenantID, sessionID, intent)
			if registerErr := u.registerRecordingArtifact(ctx, session, response, recordingArtifact, recovered); registerErr != nil {
				return nil, fmt.Errorf("register recovered recording artifact: %w", registerErr)
			}
			return response, nil
		}
		if egressStartDefinitelyFailed(err) {
			u.resolveIntent(ctx, tenantID, sessionID, intent) // LiveKit rejected it: no egress to look for
		}
		return nil, err
	}
	response := mapLiveKitEgress(info)
	// Real row under the lock before anything else can fail; if it cannot be written the new egress
	// is stopped and the call fails. The intent row is then resolved.
	if err := u.recordOrStop(ctx, tenantID, sessionID, response.EgressID, roomName); err != nil {
		return nil, err
	}
	u.resolveIntent(ctx, tenantID, sessionID, intent)
	// The start call takes seconds and holds no row lock (the lock is a side-connection advisory
	// lock, see WithEgressStartLock), so End/Cancel can finish meanwhile. We still hold the egress
	// lock here, and terminal transitions stop the session's egress under that same lock after
	// committing (on their own deadline, never the request's), so: a transition committed before
	// this re-read is seen here (we stop our own egress), one committed after waits for our lock
	// release and then stops this egress. A stop that fails anywhere is marked stop_pending and
	// retried by the reconciler.
	if fresh, freshErr := u.loadEgressControlSession(ctx, tenantID, sessionID); freshErr != nil || !egressAllowed(fresh.Status) {
		stopErr := u.stopEgressBounded(ctx, tenantID, sessionID, response.EgressID, roomName)
		cause := freshErr
		if cause == nil {
			cause = fmt.Errorf("%w: session left the egress-capable states during the egress start", domain.ErrInvalidStatusTransition)
		}
		if stopErr != nil {
			return nil, fmt.Errorf("%w; %v", stopErr, cause)
		}
		return nil, fmt.Errorf("egress %s was stopped: %w", response.EgressID, cause)
	}
	if u.afterStartRecheck != nil {
		u.afterStartRecheck()
	}
	if recordingArtifact != nil {
		if err := u.registerRecordingArtifact(ctx, session, response, recordingArtifact, info); err != nil {
			if stopErr := u.stopEgressBounded(ctx, tenantID, sessionID, response.EgressID, roomName); stopErr != nil {
				return nil, fmt.Errorf("%w; register recording artifact: %v", stopErr, err)
			}
			return nil, fmt.Errorf("register recording artifact: %w", err)
		}
	}
	return response, nil
}

type egressOutputModes struct {
	stream  bool
	file    bool
	segment bool
	image   bool
}

func hasRequestedStreamOutput(outputs []domain.LiveKitStreamOutput) bool {
	for _, output := range outputs {
		if len(output.URLs) > 0 {
			return true
		}
	}
	return false
}
