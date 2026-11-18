package usecase

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	"net/url"
	"sort"
	"strings"
	"time"
)

func (u *liveKitRuntimeUsecase) findCompatibleActiveEgress(ctx context.Context, roomName string, wanted egressOutputModes, audioOnly, videoOnly bool) (*lkproto.EgressInfo, error) {
	items, err := u.runtimeClient().ListEgress(ctx, liventoLiveKit.EgressListOptions{RoomName: roomName, Active: true})
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		request := item.GetRoomComposite()
		if request == nil || request.GetAudioOnly() != audioOnly || request.GetVideoOnly() != videoOnly {
			continue
		}
		has := egressOutputModes{
			stream:  len(request.GetStreamOutputs()) > 0,
			file:    len(request.GetFileOutputs()) > 0,
			segment: len(request.GetSegmentOutputs()) > 0,
			image:   len(request.GetImageOutputs()) > 0,
		}
		if has == wanted {
			return item, nil
		}
	}
	return nil, nil
}

func (u *liveKitRuntimeUsecase) registerRecordingArtifact(ctx context.Context, session *domain.StreamSession, response *domain.LiveKitEgressInfo, artifact *domain.GenerationArtifact, info *lkproto.EgressInfo) error {
	if artifact == nil || response == nil || u.assets == nil {
		return nil
	}
	if existing, err := u.assets.GetRecordingArtifactByEgressID(ctx, session.TenantID, response.EgressID); err == nil && existing != nil {
		response.RecordingArtifactID = existing.ID
		return nil
	}
	if request := info.GetRoomComposite(); request != nil && len(request.GetFileOutputs()) > 0 {
		filepath := strings.TrimSpace(request.GetFileOutputs()[0].GetFilepath())
		managedPrefix := fmt.Sprintf("recordings/%s/%s/", session.TenantID, session.ID)
		if strings.HasPrefix(filepath, managedPrefix) {
			artifact.StorageKey = filepath
		}
	}
	artifact.Metadata["egress_id"] = response.EgressID
	if err := u.assets.CreateArtifact(ctx, artifact); err != nil {
		return err
	}
	response.RecordingArtifactID = artifact.ID
	return nil
}

const (
	studioLayoutTokenTTL = 15 * time.Minute
	obsBrowserSourceTTL  = time.Hour
	studioAssetURLTTL    = 48 * time.Hour
)

type studioLayoutTokenClaims struct {
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	ExpiresAt       int64  `json:"expires_at"`
	// Scope is "" for the manifest token and "overlay" for the overlay-poll token; neither opens the other route.
	Scope string `json:"scope,omitempty"`
}

func (u *liveKitRuntimeUsecase) managedStudioLayoutURL(ctx context.Context, session *domain.StreamSession) (string, error) {
	return u.buildStudioLayoutURL(ctx, session, studioLayoutTokenTTL, false)
}

func (u *liveKitRuntimeUsecase) buildStudioLayoutURL(ctx context.Context, session *domain.StreamSession, tokenTTL time.Duration, force bool) (string, error) {
	if session == nil {
		return "", domain.ErrStudioLayoutUnavailable
	}
	if u.assets == nil {
		if force || len(session.Cast) > 1 {
			return "", domain.ErrStudioLayoutUnavailable
		}
		return "", nil
	}
	attachments, err := u.assets.ListSessionAssets(ctx, session.TenantID, session.ID)
	if err != nil {
		return "", err
	}
	hasComposition := force || len(session.Cast) > 1
	for _, attachment := range attachments {
		if isStudioCompositionAsset(attachment) {
			hasComposition = true
			break
		}
	}
	// A green-screen avatar, or an owner-placed avatar / order tag, needs the page even with no asset. Those reasons alone
	// are cosmetic, so an unusable page falls back to the plain video instead of failing the live.
	unavailable := func() (string, error) { return "", domain.ErrStudioLayoutUnavailable }
	if !hasComposition {
		if u.studioChromaKey(ctx, session) == "" && !hasStudioLayout(session.Metadata) {
			return "", nil
		}
		unavailable = func() (string, error) { return "", nil }
	}
	if len(session.Cast) > 1 {
		if u.mediaSourceResolver == nil {
			return "", domain.ErrStudioLayoutUnavailable
		}
		if _, err := u.mediaSourceResolver.ResolveMediaSources(ctx, session.TenantID, session.ID); err != nil {
			return "", fmt.Errorf("%w: multi-KOL media preflight failed", domain.ErrStudioLayoutUnavailable)
		}
	}
	if u.studioLayoutBaseURL == "" || len(u.studioLayoutSigningSecret) < 32 || u.layoutStorage == nil {
		return unavailable()
	}
	token, err := u.signStudioLayoutToken(studioLayoutTokenClaims{
		TenantID: session.TenantID, StreamSessionID: session.ID,
		ExpiresAt: u.clock.Now().Add(tokenTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	baseURL, err := url.Parse(u.studioLayoutBaseURL)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return unavailable()
	}
	query := baseURL.Query()
	query.Set("manifest", "/api/v1/studio-layout/"+url.PathEscape(token))
	baseURL.RawQuery = query.Encode()
	return baseURL.String(), nil
}

func (u *liveKitRuntimeUsecase) CreateOBSBrowserSource(ctx context.Context, tenantID, sessionID, actorID string) (*domain.OBSBrowserSource, error) {
	session, err := u.loadRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	layoutURL, err := u.buildStudioLayoutURL(ctx, session, obsBrowserSourceTTL, true)
	if err != nil {
		return nil, err
	}
	canPublish := false
	canSubscribe := true
	canPublishData := false
	canUpdateMetadata := false
	token, err := u.CreateToken(ctx, tenantID, sessionID, actorID, domain.LiveKitTokenRequest{
		Identity:             "obs-browser-" + session.ID + "-" + uuid.NewString(),
		Name:                 "Livento OBS Browser Source",
		Role:                 domain.LiveKitRoleViewer,
		CanPublish:           &canPublish,
		CanSubscribe:         &canSubscribe,
		CanPublishData:       &canPublishData,
		CanUpdateOwnMetadata: &canUpdateMetadata,
		ValidForSeconds:      int64(obsBrowserSourceTTL / time.Second),
		Metadata:             map[string]any{"purpose": "obs_browser_source"},
		Attributes:           map[string]string{"purpose": "obs_browser_source"},
	})
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(layoutURL)
	if err != nil {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	query := parsed.Query()
	manifestURL := strings.TrimSpace(query.Get("manifest"))
	if manifestURL == "" {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	query.Del("manifest")
	parsed.RawQuery = query.Encode()
	fragment := url.Values{}
	fragment.Set("url", token.Host)
	fragment.Set("token", token.Token)
	fragment.Set("manifest", manifestURL)
	parsed.Fragment = fragment.Encode()
	width, height := obsCanvasSize(studioCanvasFormat(session.Metadata))
	return &domain.OBSBrowserSource{
		URL:          parsed.String(),
		ExpiresAt:    token.ExpiresAt,
		Width:        width,
		Height:       height,
		FPS:          30,
		RefreshAfter: 50 * 60,
	}, nil
}

func obsCanvasSize(canvasFormat string) (int, int) {
	switch canvasFormat {
	case "landscape":
		return 1920, 1080
	case "square":
		return 1080, 1080
	default:
		return 1080, 1920
	}
}

func (u *liveKitRuntimeUsecase) GetStudioLayoutManifest(ctx context.Context, signedToken string) (*domain.StudioLayoutManifest, error) {
	if u.assets == nil || u.layoutStorage == nil {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	claims, err := u.verifyStudioLayoutToken(strings.TrimSpace(signedToken), "")
	if err != nil {
		return nil, err
	}
	session, err := u.sessions.GetSession(ctx, claims.TenantID, claims.StreamSessionID)
	if err != nil {
		return nil, domain.ErrStudioLayoutTokenInvalid
	}
	if session.Status.Terminal() || session.Status == domain.StatusCanceled {
		return nil, domain.ErrStudioLayoutTokenInvalid
	}
	attachments, err := u.assets.ListSessionAssets(ctx, claims.TenantID, claims.StreamSessionID)
	if err != nil {
		return nil, err
	}
	manifest := &domain.StudioLayoutManifest{
		StreamSessionID: session.ID,
		Title:           session.Title,
		CanvasFormat:    studioCanvasFormat(session.Metadata),
		Cast:            make([]domain.StudioLayoutCastMember, 0, len(session.Cast)),
		Assets:          make([]domain.StudioLayoutAsset, 0, len(attachments)),
		Layout:          studioLayoutFromMetadata(session.Metadata),
	}
	for _, member := range session.Cast {
		manifest.Cast = append(manifest.Cast, domain.StudioLayoutCastMember{
			AIHostID: member.AIHostID, Role: member.Role, Position: member.Position,
		})
	}
	if key := u.studioChromaKey(ctx, session); key != "" {
		manifest.Chroma = &domain.StudioLayoutChroma{Key: key}
	}
	if len(session.Cast) > 1 {
		sources, resolveErr := u.resolveSecondaryStudioSources(ctx, session)
		if resolveErr != nil {
			return nil, resolveErr
		}
		manifest.MediaSources = sources
	}
	for _, attachment := range attachments {
		if !isStudioCompositionAsset(attachment) {
			continue
		}
		assetURL, signErr := u.layoutAssetURL(ctx, attachment.Artifact)
		if signErr != nil {
			return nil, signErr
		}
		if assetURL == "" {
			continue
		}
		playback := attachment.PlaybackConfig
		if attachment.Role == domain.RoleAudioTrack && playback.DuckingLevel == 0 && playback.FadeMS == 0 {
			playback.DuckingEnabled = true
			playback.DuckingLevel = 0.28
			playback.FadeMS = 320
		}
		manifest.Assets = append(manifest.Assets, domain.StudioLayoutAsset{
			AttachmentID: attachment.ID,
			Role:         attachment.Role, SortOrder: attachment.SortOrder,
			Type: attachment.Artifact.Type, Format: attachment.Artifact.Format,
			DurationMS: attachment.Artifact.DurationMS, URL: assetURL,
			Playback:    playback,
			DisplayName: studioAssetDisplayName(attachment.Artifact),
		})
	}
	if u.overlayApplies(ctx, session) {
		// A signing failure just leaves the overlay off: the picture stays valid without the card.
		if token, signErr := u.signStudioLayoutToken(studioLayoutTokenClaims{
			TenantID: session.TenantID, StreamSessionID: session.ID,
			ExpiresAt: u.clock.Now().Add(studioOverlayTokenTTL).Unix(), Scope: studioOverlayScope,
		}); signErr == nil {
			// With assets or a keyed avatar the page keeps its background and avatar and draws the card on top; only a
			// session with neither collapses to the minimal layout that matches the default grid.
			// An owner-placed avatar or tag also needs the full page, the one that honours the placement.
			manifest.OverlayToken = token
			manifest.Minimal = !hasStudioCompositionAsset(attachments) && manifest.Chroma == nil && manifest.Layout == nil
		}
	}
	// A P0 live always runs on the layout page when the studio feature is on, so an empty one (no asset, key, placement or
	// card yet) must still look like the default grid until the owner edits it live.
	if !manifest.Minimal && u.studioOverlayEnabled && manifest.Chroma == nil && manifest.Layout == nil && !hasStudioCompositionAsset(attachments) {
		if p0, p0Err := u.isFacebookP0(ctx, session); p0Err == nil && p0 {
			manifest.Minimal = true
		}
	}
	return manifest, nil
}

func (u *liveKitRuntimeUsecase) resolveSecondaryStudioSources(ctx context.Context, session *domain.StreamSession) ([]domain.StudioLayoutMediaSource, error) {
	if u.mediaSourceResolver == nil || session == nil {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	sources, err := u.mediaSourceResolver.ResolveMediaSources(ctx, session.TenantID, session.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: multi-KOL media sources unavailable", domain.ErrStudioLayoutUnavailable)
	}
	expected := make(map[string]domain.StreamCastMember)
	for _, member := range session.Cast {
		if member.Role == domain.StreamCastRoleCohost {
			expected[member.AIHostID] = member
		}
	}
	secondary := make([]domain.StudioLayoutMediaSource, 0, len(expected))
	seen := make(map[string]struct{}, len(expected))
	for _, source := range sources {
		member, ok := expected[source.AIHostID]
		if !ok || source.Primary || source.Role != domain.StreamCastRoleCohost || source.Position != member.Position {
			continue
		}
		if _, duplicate := seen[source.AIHostID]; duplicate {
			return nil, domain.ErrStudioLayoutUnavailable
		}
		seen[source.AIHostID] = struct{}{}
		secondary = append(secondary, source)
	}
	if len(secondary) != len(expected) {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	sort.SliceStable(secondary, func(i, j int) bool { return secondary[i].Position < secondary[j].Position })
	return secondary, nil
}

func studioCanvasFormat(metadata map[string]any) string {
	if metadata != nil {
		if value, ok := metadata["studio_canvas_format"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "landscape", "square", "portrait":
				return strings.ToLower(strings.TrimSpace(value))
			}
		}
	}
	return "portrait"
}

func studioEgressEncoding(canvasFormat string) (preset string, width, height int32) {
	switch canvasFormat {
	case "landscape":
		return "H264_1080P_30", 0, 0
	case "square":
		return "", 1080, 1080
	default:
		return "PORTRAIT_H264_1080P_30", 0, 0
	}
}
