package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func executionIdentity(session *domain.AIRuntimeSession) (executioncontract.Identity, error) {
	if session == nil || session.Metadata["execution_contract"] != executioncontract.Version {
		return executioncontract.Identity{}, fmt.Errorf("%w: execution contract unavailable", domain.ErrAIRuntimeUnavailable)
	}
	generation, _ := session.Metadata["execution_generation"].(string)
	identity := executioncontract.Identity{
		TenantID: session.TenantID, BusinessSessionID: session.StreamSessionID,
		RuntimeSessionID: session.RuntimeSessionID, Generation: generation,
	}
	if !identity.Valid() {
		return identity, fmt.Errorf("%w: incomplete execution identity", domain.ErrAIRuntimeUnavailable)
	}
	return identity, nil
}

func (u *aiRuntimeControlUsecase) GetExecution(ctx context.Context, tenantID, streamSessionID string) (executioncontract.State, executioncontract.Capabilities, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.State{}, executioncontract.Capabilities{}, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return executioncontract.State{}, executioncontract.Capabilities{}, err
	}
	client, ok := u.runtime().(RuntimeExecutionClient)
	if !ok {
		return executioncontract.State{}, executioncontract.Capabilities{}, domain.ErrAIRuntimeUnavailable
	}
	state, capabilities, err := client.GetExecution(ctx, identity.RuntimeSessionID)
	if err != nil {
		return state, capabilities, err
	}
	if state.Identity != identity {
		return executioncontract.State{}, capabilities, fmt.Errorf("%w: stale execution generation", domain.ErrAIRuntimeInvalidTransition)
	}
	return state, capabilities, nil
}

func (u *aiRuntimeControlUsecase) RequestExecutionCommand(ctx context.Context, tenantID, streamSessionID, actorID, commandID string, command executioncontract.Command, requestedAt time.Time) (executioncontract.CommandOutcome, bool, error) {
	if command == executioncontract.Start {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: start requires expected execution identity", domain.ErrValidation)
	}
	state, _, err := u.GetExecution(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if requestedAt.IsZero() {
		requestedAt = time.Now().UTC()
	}
	req := executioncontract.CommandRequest{
		Identity: state.Identity, CommandID: strings.TrimSpace(commandID), Command: command,
		ActorID: strings.TrimSpace(actorID), RequestedAt: requestedAt,
	}
	if req.ActorID == "" {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: actor required", domain.ErrValidation)
	}
	client, ok := u.runtime().(RuntimeExecutionClient)
	if !ok {
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeUnavailable
	}
	return client.RequestExecutionCommand(ctx, state.RuntimeSessionID, req)
}

// RequestAutonomousStart uses the existing command transport. The caller must
// pin the execution it reviewed; a stale browser/request cannot start a newer one.
func (u *aiRuntimeControlUsecase) RequestAutonomousStart(ctx context.Context, tenantID, streamSessionID, actorID string, expected executioncontract.Identity) (executioncontract.CommandOutcome, bool, error) {
	if !expected.Valid() || expected.TenantID != tenantID || expected.BusinessSessionID != streamSessionID || strings.TrimSpace(actorID) == "" {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: exact execution identity and actor required", domain.ErrValidation)
	}
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if identity != expected || session.Status != domain.AIRuntimeSessionStatusActive || session.CreatedAt.IsZero() {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: stale or inactive execution", domain.ErrAIRuntimeInvalidTransition)
	}
	if err := u.requireLiveForFacebookP0(ctx, tenantID, streamSessionID); err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	client, ok := u.runtime().(RuntimeExecutionClient)
	if !ok {
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeUnavailable
	}
	state, caps, err := client.GetExecution(ctx, identity.RuntimeSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if state.Identity != identity {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: stale generation", domain.ErrAIRuntimeInvalidTransition)
	}
	if !caps.Supports("command.start", "content.approved_speech.v1") {
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeUnavailable
	}
	if state.Phase == executioncontract.Ending || state.Phase == executioncontract.Ended || state.Phase == executioncontract.Failed {
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeInvalidTransition
	}
	// An already-claimed intent must be queried by the same deterministic command,
	// even if readiness later changed. Runtime returns the stored truthful outcome.
	if state.StartCommandID == "" && (!state.RuntimeReady || state.Phase != executioncontract.Ready || !state.MediaReadiness.Ready() || state.ApprovedEnvelopeHash == "") {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: binding/media/runtime not ready", domain.ErrAIRuntimeInvalidTransition)
	}
	if state.StartCommandID == "" {
		readiness, err := u.runtime().Readiness(ctx)
		if err != nil {
			return executioncontract.CommandOutcome{}, false, err
		}
		if !readiness.OK || (state.Healthy != nil && !*state.Healthy) {
			return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: dependencies not ready", domain.ErrAIRuntimeUnavailable)
		}
	}
	req := executioncontract.CommandRequest{Identity: identity, CommandID: executioncontract.StartCommandID(identity), Command: executioncontract.Start, ActorID: strings.TrimSpace(actorID), RequestedAt: session.CreatedAt.UTC()}
	outcome, replayed, err := client.RequestExecutionCommand(ctx, identity.RuntimeSessionID, req)
	if err != nil {
		return outcome, replayed, err
	}
	if outcome.Identity != identity || outcome.CommandID != req.CommandID || outcome.Command != executioncontract.Start ||
		(outcome.Status != "accepted" && outcome.Status != "applied" && outcome.Status != "rejected") ||
		(outcome.Status != "rejected" && outcome.OpeningTurnID != req.CommandID+":opening") {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: invalid start receipt", domain.ErrAIRuntimeUnavailable)
	}
	return outcome, replayed, nil
}
