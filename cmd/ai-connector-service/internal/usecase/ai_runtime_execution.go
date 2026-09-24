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
