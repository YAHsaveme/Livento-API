package usecase

import (
	"context"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/ttlflight"
)

const (
	// studioOverlayTokenTTL covers the longest live; an expired token only hides the card.
	studioOverlayTokenTTL = 12 * time.Hour
	studioOverlayScope    = "overlay"
	studioOverlayCacheTTL = time.Second
)

// overlayApplies is true only when the overlay flag is on, the tenant is allowed and the session's order
// tracking is on. Any doubt (resolver down, error) is "no overlay": the live then keeps the default grid.
func (u *liveKitRuntimeUsecase) overlayApplies(ctx context.Context, session *domain.StreamSession) bool {
	if session == nil || !u.studioOverlayEnabled || u.overlayResolver == nil || !u.overlayTenantAllowed(session.TenantID) {
		return false
	}
	state, err := u.overlayState(ctx, session.TenantID, session.ID)
	return err == nil && state.Enabled
}

func (u *liveKitRuntimeUsecase) overlayTenantAllowed(tenantID string) bool {
	if len(u.overlayTenantAllowlist) == 0 {
		return true
	}
	_, ok := u.overlayTenantAllowlist[tenantID]
	return ok
}

// overlayState is cached for a second per session and shares one in-flight ai-connector call between callers.
func (u *liveKitRuntimeUsecase) overlayState(ctx context.Context, tenantID, sessionID string) (domain.StudioOverlayState, error) {
	return u.overlayCache.Do(ctx, tenantID+"/"+sessionID, func(ctx context.Context) (domain.StudioOverlayState, error) {
		return u.overlayResolver.ResolveOverlay(ctx, tenantID, sessionID)
	})
}

// GetStudioOverlay serves the public overlay poll. A token that is wrong, expired or of another scope is
// ErrStudioLayoutTokenInvalid (404, no reason); every other problem hides the card, never the stream.
func (u *liveKitRuntimeUsecase) GetStudioOverlay(ctx context.Context, signedToken string) (*domain.StudioOverlay, error) {
	if !u.studioOverlayEnabled || u.overlayResolver == nil {
		return nil, domain.ErrStudioLayoutTokenInvalid
	}
	claims, err := u.verifyStudioLayoutToken(strings.TrimSpace(signedToken), studioOverlayScope)
	if err != nil {
		return nil, err
	}
	out := &domain.StudioOverlay{V: 1}
	session, err := u.sessions.GetSession(ctx, claims.TenantID, claims.StreamSessionID)
	if err != nil || session.Status.Terminal() || session.Status == domain.StatusCanceled {
		return out, nil
	}
	state, err := u.overlayState(ctx, claims.TenantID, claims.StreamSessionID)
	if err != nil || !state.Enabled {
		return out, nil
	}
	out.Seq = state.Seq
	if state.Code != "" {
		code := state.Code
		out.Code = &code
	}
	return out, nil
}

func newOverlayCache() *ttlflight.Group[domain.StudioOverlayState] {
	return ttlflight.New[domain.StudioOverlayState](studioOverlayCacheTTL)
}

func overlayAllowlist(tenants []string) map[string]struct{} {
	set := make(map[string]struct{}, len(tenants))
	for _, tenant := range tenants {
		if tenant = strings.TrimSpace(tenant); tenant != "" {
			set[tenant] = struct{}{}
		}
	}
	return set
}

// hasStudioCompositionAsset: a session with its own background/overlay/video keeps its current layout; the
// minimal overlay layout would drop those assets.
func hasStudioCompositionAsset(attachments []*domain.SessionAssetAttachment) bool {
	for _, attachment := range attachments {
		if isStudioCompositionAsset(attachment) {
			return true
		}
	}
	return false
}

// hasCompositionAssets reports whether the session has a background/overlay/video asset to draw. If the assets cannot
// be read the answer is "no": the optional layout page is skipped and the live keeps the default grid.
func (u *liveKitRuntimeUsecase) hasCompositionAssets(ctx context.Context, session *domain.StreamSession) bool {
	if session == nil || u.assets == nil {
		return false
	}
	attachments, err := u.assets.ListSessionAssets(ctx, session.TenantID, session.ID)
	return err == nil && hasStudioCompositionAsset(attachments)
}

// overlayLayoutApplies is overlayApplies restricted to sessions with no composition asset. If the assets cannot
// be read the answer is "no": the session keeps today's behaviour.
func (u *liveKitRuntimeUsecase) overlayLayoutApplies(ctx context.Context, session *domain.StreamSession) bool {
	if session == nil || u.assets == nil {
		return false
	}
	attachments, err := u.assets.ListSessionAssets(ctx, session.TenantID, session.ID)
	return err == nil && !hasStudioCompositionAsset(attachments) && u.overlayApplies(ctx, session)
}
