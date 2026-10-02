package usecase

import (
	"context"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// P0-FB-010 egress rules for Facebook P0 sessions:
//   - only the server-orchestrated media join starts egress (no owner trigger);
//   - the only output is the session's own 009 binding destination, by id;
//   - no direct RTMP URL, stream output or other secret, whatever
//     LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED says;
//   - the P0 encoding profile (2 s GOP, AAC, portrait canvas by default).

type p0SessionChecker interface {
	IsFacebookP0(ctx context.Context, tenantID, sessionID string) (bool, error)
}

// P0EgressProfile holds the DR-CONFIG-001 implementation defaults. They are
// configuration, not rules (M2 is unverified): change them by env, not code.
type P0EgressProfile struct {
	KeyFrameIntervalSec float64
	AudioCodec          string
	// CanvasOverride forces one canvas ("portrait", "landscape", "square");
	// empty follows studio_canvas_format and defaults to portrait 1080x1920.
	CanvasOverride string
}

func (p P0EgressProfile) withDefaults() P0EgressProfile {
	if p.KeyFrameIntervalSec <= 0 {
		p.KeyFrameIntervalSec = 2
	}
	if strings.TrimSpace(p.AudioCodec) == "" {
		p.AudioCodec = "AAC"
	}
	return p
}

func (p P0EgressProfile) apply(options *liventoLiveKit.EgressOptions, sessionCanvas string) {
	canvas := sessionCanvas
	if p.CanvasOverride != "" {
		canvas = p.CanvasOverride
	}
	options.EncodingPreset = ""
	switch canvas {
	case "landscape":
		options.VideoWidth, options.VideoHeight = 1920, 1080
	case "square":
		options.VideoWidth, options.VideoHeight = 1080, 1080
	default:
		options.VideoWidth, options.VideoHeight = 1080, 1920
	}
	options.KeyFrameIntervalSec = p.KeyFrameIntervalSec
	options.AudioCodec = p.AudioCodec
}

// p0EgressCall marks a start coming from the media join for one destination.
type p0EgressCall struct {
	destinationID string
}

func (u *liveKitRuntimeUsecase) isFacebookP0(ctx context.Context, session *domain.StreamSession) (bool, error) {
	if u.p0Sessions == nil {
		return false, nil
	}
	return u.p0Sessions.IsFacebookP0(ctx, session.TenantID, session.ID)
}

// enforceP0Egress applies the P0 rules; it is a no-op for other sessions.
func (u *liveKitRuntimeUsecase) enforceP0Egress(ctx context.Context, session *domain.StreamSession, req domain.LiveKitStartEgressRequest, call *p0EgressCall) error {
	p0, err := u.isFacebookP0(ctx, session)
	if err != nil {
		return err
	}
	if !p0 {
		if call != nil {
			return fmt.Errorf("%w: media egress requires a Facebook P0 session", domain.ErrValidation)
		}
		return nil
	}
	// Direct secrets are refused even when the compatibility switch allows them.
	if containsDirectOutputSecrets(req) || len(req.RTMPURLs) > 0 || len(req.StreamOutputs) > 0 {
		return domain.ErrDirectOutputSecretsDisabled
	}
	if call == nil {
		return domain.ErrServerOrchestratedEgress
	}
	if len(req.DestinationIDs) != 1 || strings.TrimSpace(req.DestinationIDs[0]) != call.destinationID {
		return fmt.Errorf("%w: P0 egress accepts only the session binding destination", domain.ErrValidation)
	}
	if req.FileOutput != nil || req.SegmentOutput != nil || req.ImageOutput != nil || req.AudioOnly || req.VideoOnly ||
		strings.TrimSpace(req.CustomBaseURL) != "" {
		return fmt.Errorf("%w: P0 egress is a single composite stream to the binding destination", domain.ErrValidation)
	}
	if u.mediaBinder == nil {
		return domain.ErrBroadcastDestinationUnavailable
	}
	binding, err := u.mediaBinder.LiveBinding(ctx, session.TenantID, session.ID)
	if err != nil {
		return err
	}
	if binding.DestinationID != call.destinationID ||
		(binding.State != domain.MediaPlatformBindingBound && binding.State != domain.MediaPlatformBindingPublished) {
		return fmt.Errorf("%w: destination is not this session's bound Facebook Live", domain.ErrValidation)
	}
	return nil
}

// StartMediaEgress is the internal entry point of the media join. It starts,
// or reuses, the one composite egress to the session's binding destination.
func (u *liveKitRuntimeUsecase) StartMediaEgress(ctx context.Context, tenantID, sessionID, destinationID string) (*domain.LiveKitEgressInfo, error) {
	destinationID = strings.TrimSpace(destinationID)
	if destinationID == "" {
		return nil, fmt.Errorf("%w: destination id is required", domain.ErrValidation)
	}
	return u.startEgress(ctx, tenantID, sessionID, "system:media-join",
		domain.LiveKitStartEgressRequest{DestinationIDs: []string{destinationID}}, &p0EgressCall{destinationID: destinationID})
}
