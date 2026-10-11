package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-010 media evidence producer. stream-service computes media readiness
// and first-broadcast correlation; ai-connector is the only caller of the
// Runtime evidence route (admin auth). It fills the identity from the current
// mapping, assigns the sequence, forwards, and records D6 on an applied
// runtime_ready.

// OpeningMedia is the additive Runtime read (D4) of the opening receipt.
type OpeningMedia struct {
	OpeningTurnID        string     `json:"opening_turn_id"`
	MediaUtteranceID     string     `json:"media_utterance_id"`
	ApprovedEnvelopeHash string     `json:"approved_envelope_hash"`
	PlaybackStartedAt    *time.Time `json:"playback_started_at"`
}

type RuntimeMediaEvidenceClient interface {
	GetExecutionWithOpening(ctx context.Context, runtimeSessionID string) (executioncontract.State, *OpeningMedia, error)
	SubmitExecutionEvidence(ctx context.Context, runtimeSessionID string, evidence executioncontract.Evidence) (executioncontract.State, error)
}

func (c *HTTPAIRuntimeClient) GetExecutionWithOpening(ctx context.Context, runtimeSessionID string) (executioncontract.State, *OpeningMedia, error) {
	var response struct {
		State        executioncontract.State `json:"state"`
		OpeningMedia *OpeningMedia           `json:"opening_media"`
	}
	err := c.doJSON(ctx, http.MethodGet, runtimeSessionPath(runtimeSessionID)+"/execution", nil, &response, runtimeAuthViewer, "", "")
	return response.State, response.OpeningMedia, err
}

// SubmitExecutionEvidence posts one evidence event with the admin credential.
func (c *HTTPAIRuntimeClient) SubmitExecutionEvidence(ctx context.Context, runtimeSessionID string, evidence executioncontract.Evidence) (executioncontract.State, error) {
	var response struct {
		State executioncontract.State `json:"state"`
	}
	err := c.doJSON(ctx, http.MethodPost, runtimeSessionPath(runtimeSessionID)+"/execution/evidence", evidence, &response, runtimeAuthAdmin, "", "")
	return response.State, err
}

// MediaEvidenceInput is what stream-service may state. Identity, sequence and
// phase are never accepted from the caller.
type MediaEvidenceInput struct {
	Kind               executioncontract.EvidenceKind `json:"kind"`
	ExpectedGeneration string                         `json:"expected_generation"`
	ReadinessID        string                         `json:"readiness_id"`
	DestinationID      string                         `json:"destination_id"`
	SourceID           string                         `json:"source_id"`
	EgressID           string                         `json:"egress_id"`
	MediaReady         bool                           `json:"media_ready"`
	PlatformReady      bool                           `json:"platform_ready"`
	OpeningTurnID      string                         `json:"opening_turn_id"`
	MediaUtteranceID   string                         `json:"media_utterance_id"`
	MediaEvidenceID    string                         `json:"media_evidence_id"`
	OccurredAt         time.Time                      `json:"occurred_at"`
}

// MediaEvidenceError carries a stable code (stale_generation, uncorrelated_media,
// already_live, ...) that stream-service acts on.
type MediaEvidenceError struct{ Code string }

func (e *MediaEvidenceError) Error() string { return "media evidence rejected: " + e.Code }

type MediaExecution struct {
	State   executioncontract.State
	Opening *OpeningMedia
}

type MediaEvidenceResult struct {
	Status string // applied | replayed
	State  executioncontract.State
}

func (u *aiRuntimeControlUsecase) GetMediaExecution(ctx context.Context, tenantID, streamSessionID string) (MediaExecution, error) {
	session, identity, client, err := u.mediaEvidenceContext(ctx, tenantID, streamSessionID)
	if err != nil {
		return MediaExecution{}, err
	}
	state, opening, err := client.GetExecutionWithOpening(ctx, identity.RuntimeSessionID)
	if err != nil {
		return MediaExecution{}, err
	}
	if state.Identity != identity {
		return MediaExecution{}, &MediaEvidenceError{Code: string(executioncontract.ReasonStaleGeneration)}
	}
	_ = session
	return MediaExecution{State: state, Opening: opening}, nil
}

func (u *aiRuntimeControlUsecase) mediaEvidenceContext(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, executioncontract.Identity, RuntimeMediaEvidenceClient, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, executioncontract.Identity{}, nil, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return nil, identity, nil, err
	}
	client, ok := u.runtime().(RuntimeMediaEvidenceClient)
	if !ok {
		return nil, identity, nil, domain.ErrAIRuntimeUnavailable
	}
	return session, identity, client, nil
}

// SubmitMediaEvidence accepts only runtime_ready carrying media readiness and
// first_ai_broadcast.
func (u *aiRuntimeControlUsecase) SubmitMediaEvidence(ctx context.Context, tenantID, streamSessionID string, in MediaEvidenceInput) (MediaEvidenceResult, error) {
	session, identity, client, err := u.mediaEvidenceContext(ctx, tenantID, streamSessionID)
	if err != nil {
		return MediaEvidenceResult{}, err
	}
	if session.Status != domain.AIRuntimeSessionStatusActive {
		return MediaEvidenceResult{}, &MediaEvidenceError{Code: string(executioncontract.ReasonInvalidLifecycleState)}
	}
	if strings.TrimSpace(in.ExpectedGeneration) != identity.Generation {
		return MediaEvidenceResult{}, &MediaEvidenceError{Code: string(executioncontract.ReasonStaleGeneration)}
	}
	if in.Kind != executioncontract.RuntimeReady && in.Kind != executioncontract.FirstAIBroadcast {
		return MediaEvidenceResult{}, fmt.Errorf("%w: only runtime_ready and first_ai_broadcast are accepted", domain.ErrValidation)
	}
	if strings.TrimSpace(in.ReadinessID) == "" || strings.TrimSpace(in.DestinationID) == "" || strings.TrimSpace(in.SourceID) == "" {
		return MediaEvidenceResult{}, fmt.Errorf("%w: readiness_id, destination_id and source_id are required", domain.ErrValidation)
	}

	var result MediaEvidenceResult
	for attempt := 0; attempt < 2; attempt++ {
		state, _, err := client.GetExecutionWithOpening(ctx, identity.RuntimeSessionID)
		if err != nil {
			return MediaEvidenceResult{}, err
		}
		if state.Identity != identity {
			return MediaEvidenceResult{}, &MediaEvidenceError{Code: string(executioncontract.ReasonStaleGeneration)}
		}
		evidence, replay, err := buildMediaEvidence(state, in, u.clock())
		if err != nil {
			return MediaEvidenceResult{}, err
		}
		if replay {
			result = MediaEvidenceResult{Status: "replayed", State: state}
		} else {
			next, err := client.SubmitExecutionEvidence(ctx, identity.RuntimeSessionID, evidence)
			if code := runtimeRejectionCode(err); code == string(executioncontract.ReasonStaleSequence) && attempt == 0 {
				continue // one retry with a fresh sequence
			} else if code != "" {
				return MediaEvidenceResult{}, &MediaEvidenceError{Code: code}
			} else if err != nil {
				return MediaEvidenceResult{}, err
			}
			result = MediaEvidenceResult{Status: "applied", State: next}
		}
		break
	}
	if result.Status == "" {
		return MediaEvidenceResult{}, &MediaEvidenceError{Code: string(executioncontract.ReasonStaleSequence)}
	}
	if in.Kind == executioncontract.RuntimeReady {
		if err := u.recordMediaReadiness(ctx, tenantID, streamSessionID, identity, in); err != nil {
			return MediaEvidenceResult{}, err
		}
	}
	return result, nil
}

// buildMediaEvidence builds the Runtime event for the current state. replay is
// true when the same readiness is already applied (nothing to send).
func buildMediaEvidence(state executioncontract.State, in MediaEvidenceInput, now time.Time) (executioncontract.Evidence, bool, error) {
	occurred := in.OccurredAt.UTC()
	if in.OccurredAt.IsZero() {
		occurred = now.UTC()
	}
	media := &executioncontract.MediaReadiness{
		ReadinessID: in.ReadinessID, DestinationID: in.DestinationID, SourceID: in.SourceID,
		MediaReady: in.MediaReady, PlatformReady: in.PlatformReady,
	}
	base := executioncontract.Evidence{Identity: state.Identity, Sequence: state.Sequence + 1, OccurredAt: occurred}
	switch in.Kind {
	case executioncontract.RuntimeReady:
		if !media.Ready() {
			return base, false, &MediaEvidenceError{Code: string(executioncontract.ReasonRuntimeNotReady)}
		}
		if state.RuntimeReady {
			if state.MediaReadiness != nil && *state.MediaReadiness == *media {
				return base, true, nil
			}
			if !executioncontract.CanRenewMediaReadiness(state, media) {
				return base, false, &MediaEvidenceError{Code: string(executioncontract.ReasonInvalidLifecycleState)}
			}
		}
		base.Kind, base.Phase, base.MediaReadiness = executioncontract.RuntimeReady, executioncontract.Ready, media
	case executioncontract.FirstAIBroadcast:
		// The Runtime rechecks the receipt; the readiness and opening turn are
		// also checked here so an uncorrelated write is never sent.
		if !state.MediaReadiness.Ready() || state.MediaReadiness.ReadinessID != in.ReadinessID || *state.MediaReadiness != *media ||
			state.OpeningTurnID == "" || state.OpeningTurnID != in.OpeningTurnID ||
			strings.TrimSpace(in.MediaUtteranceID) == "" || strings.TrimSpace(in.MediaEvidenceID) == "" {
			return base, false, &MediaEvidenceError{Code: "uncorrelated_media"}
		}
		phase := state.Phase
		if phase != executioncontract.Warming && phase != executioncontract.Selling {
			phase = executioncontract.Warming
		}
		base.Kind, base.Phase, base.MediaReadiness = executioncontract.FirstAIBroadcast, phase, media
		base.OpeningTurnID, base.MediaUtteranceID, base.MediaEvidenceID = in.OpeningTurnID, in.MediaUtteranceID, in.MediaEvidenceID
	}
	return base, false, nil
}

// runtimeRejectionCode extracts the Runtime contract code from a 409.
func runtimeRejectionCode(err error) string {
	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
		return ""
	}
	var detail struct {
		Code string `json:"code"`
	}
	if json.Unmarshal([]byte(httpErr.Detail), &detail) == nil && detail.Code != "" {
		return detail.Code
	}
	if code, _, ok := strings.Cut(httpErr.Detail, ":"); ok {
		return strings.TrimSpace(code)
	}
	return strings.TrimSpace(httpErr.Detail)
}

// recordMediaReadiness merges D6. Replays keep the original recorded_at.
func (u *aiRuntimeControlUsecase) recordMediaReadiness(ctx context.Context, tenantID, streamSessionID string, identity executioncontract.Identity, in MediaEvidenceInput) error {
	recordedAt := u.clock().UTC().Format(time.RFC3339Nano)
	if current, err := u.sessions.GetRuntimeSession(ctx, tenantID, streamSessionID); err == nil {
		if existing, _ := current.Metadata[executioncontract.MediaReadinessKey].(map[string]any); existing != nil && existing["readiness_id"] == in.ReadinessID {
			if at, _ := existing["recorded_at"].(string); at != "" {
				recordedAt = at
			}
		}
	}
	_, err := u.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, streamSessionID, map[string]any{
		executioncontract.MediaReadinessKey: map[string]any{
			"generation": identity.Generation, "runtime_session_id": identity.RuntimeSessionID,
			"readiness_id": in.ReadinessID, "destination_id": in.DestinationID, "source_id": in.SourceID,
			"egress_id": in.EgressID, "recorded_at": recordedAt,
		},
	})
	if err != nil {
		return fmt.Errorf("persist media readiness: %w", err)
	}
	return nil
}

// requireLiveForFacebookP0 is the FLAG-010-3 hunk of RequestAutonomousStart:
// with the media join enabled, a Facebook P0 opening is never spoken into an
// unpublished Live. Other sessions and a disabled flag are unaffected.
func (u *aiRuntimeControlUsecase) requireLiveForFacebookP0(ctx context.Context, tenantID, streamSessionID string) error {
	if !u.requireLiveFacebook {
		return nil
	}
	binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	if err != nil {
		return err
	}
	if binding.Platform == "facebook" && binding.CatalogPreparationMode != "legacy" && binding.StreamStatus != "live" {
		return fmt.Errorf("%w: Facebook P0 start requires the Live to be published (status live)", domain.ErrAIRuntimeInvalidTransition)
	}
	return nil
}
