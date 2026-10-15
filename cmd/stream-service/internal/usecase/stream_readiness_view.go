package usecase

import (
	"context"
	"errors"
	"slices"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func (u *streamUsecase) GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*domain.SessionReadiness, error) {
	session, readiness, err := u.repo.GetSessionReadiness(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	_, bound := readiness.BoundGeneration()
	view := &domain.SessionReadiness{
		SessionID: session.ID, Status: session.Status, PreparationMode: readiness.CatalogPreparationMode,
		Runtime:  domain.RuntimeReadinessView{Status: readiness.RuntimeStatus, MerchantBindingVerified: bound},
		Platform: domain.PlatformReadinessView{Platform: session.Platform, LiveBindingState: readiness.LiveBindingState},
		Blockers: []string{}, EvidenceSource: "server_verified",
	}
	gatePasses := true
	if !readiness.Legacy() {
		if readiness.RuntimeStatus != "active" {
			view.Blockers = append(view.Blockers, "runtime_not_active")
		}
		if !bound {
			view.Blockers = append(view.Blockers, "merchant_binding_required")
			gatePasses = false
		}
	}
	if session.Platform == domain.PlatformFacebook {
		bindingErr := readiness.FacebookBindingError()
		view.Platform.LiveBound = bindingErr == nil
		if bindingErr != nil {
			gatePasses = false
			blocker := "facebook_live_binding_required"
			if errors.Is(bindingErr, domain.ErrPlatformBindingDenied) {
				blocker = "platform_binding_forbidden"
			}
			view.Blockers = append(view.Blockers, blocker)
		}
	}
	eligible := slices.Contains([]domain.StreamStatus{domain.StatusReady, domain.StatusLive, domain.StatusPaused}, session.Status)
	if !eligible {
		view.Blockers = append(view.Blockers, "session_not_ready")
	}
	if gate, ok := u.options.MediaGate.(interface {
		MediaBlocker(ctx context.Context, tenantID, sessionID string) string
	}); ok && session.Platform == domain.PlatformFacebook && !eligible {
		if reason := gate.MediaBlocker(ctx, tenantID, sessionID); reason != "" {
			view.Blockers = append(view.Blockers, reason)
		}
	}
	view.DependencyReady = eligible && gatePasses
	// Media readiness is claimed only from the API-produced P0-FB-010 evidence for
	// the CURRENT generation (the same MediaReadyGeneration that READY and GoLive
	// require), with the media join enabled and every dependency gate passing. No
	// client metadata, runtime binding or stream status can establish it. Viewer
	// readiness needs first-broadcast evidence and is never claimed here.
	generation, mediaOK := readiness.MediaReadyGeneration()
	if u.options.MediaGate != nil && readiness.FacebookP0() && mediaOK && view.DependencyReady &&
		u.options.MediaGate.MediaLive(ctx, tenantID, sessionID, generation) {
		view.MediaReady = true
		view.Blockers = append(view.Blockers, "viewer_readiness_unverified")
		return view, nil
	}
	view.Blockers = append(view.Blockers, "media_capability_unavailable")
	return view, nil
}
