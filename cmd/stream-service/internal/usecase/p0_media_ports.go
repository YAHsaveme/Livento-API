package usecase

import (
	"context"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// Ports of the P0-FB-010 media join. Production implementations are the
// LiveKit client, the platform-connector and ai-connector internal HTTP clients
// and the PostgreSQL repository; tests use labeled doubles.

// MediaLiveKit is the read/stop side of the LiveKit server API.
type MediaLiveKit interface {
	Host() string
	ListParticipants(ctx context.Context, room string) ([]*lkproto.ParticipantInfo, error)
	ListEgress(ctx context.Context, opts liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error)
	StopEgress(ctx context.Context, egressID string) (*lkproto.EgressInfo, error)
}

// MediaEgressStarter starts (or reuses) the one composite egress to the
// session's binding destination.
type MediaEgressStarter interface {
	StartMediaEgress(ctx context.Context, tenantID, sessionID, destinationID string) (*domain.LiveKitEgressInfo, error)
}

// MediaPlatformClient is the platform-connector internal API. No method
// returns, or accepts, a stream URL or key.
type MediaPlatformClient interface {
	LiveBinding(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error)
	LiveHealth(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveHealth, error)
	Publish(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error)
	End(ctx context.Context, tenantID, sessionID string) (domain.MediaLiveBinding, error)
}

// MediaRuntimeClient is the ai-connector internal evidence API.
type MediaRuntimeClient interface {
	GetExecution(ctx context.Context, tenantID, sessionID string) (domain.MediaExecutionView, error)
	SubmitRuntimeReady(ctx context.Context, tenantID, sessionID string, evidence domain.RuntimeReadyEvidence) error
	SubmitFirstBroadcast(ctx context.Context, tenantID, sessionID string, evidence domain.FirstBroadcastEvidence) error
}

// MediaReadyTrigger asks stream-service to run its own READY verification.
type MediaReadyTrigger interface {
	ConfirmRuntimeReady(ctx context.Context, tenantID, sessionID string, callback domain.RuntimeCallback) (*domain.StreamSession, error)
}
