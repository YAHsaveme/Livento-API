package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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
		u.recordExecutionEvidence(ctx, session, identity, executioncontract.State{}, err)
		return state, capabilities, err
	}
	u.recordExecutionEvidence(ctx, session, identity, state, nil)
	if state.Identity != identity {
		return executioncontract.State{}, capabilities, fmt.Errorf("%w: stale execution generation", domain.ErrAIRuntimeInvalidTransition)
	}
	// Reconcile a lost End watcher: Runtime ENDING for an audited applied
	// End/Emergency End drives the business stream to ending (idempotent).
	if state.Phase == executioncontract.Ending || state.Phase == executioncontract.Ended {
		if store, ok := u.sessions.(domain.AIRuntimeExecutionCommandRepository); ok {
			if record, findErr := store.FindAppliedTerminalCommand(ctx, identity); findErr == nil && record != nil {
				var endReason executioncontract.ReasonCode
				if record.Outcome != nil {
					endReason = record.Outcome.AppliedEndReason
				}
				u.notifyExecutionEnding(ctx, identity, record.Request.Command, endReason)
			}
		}
	}
	return state, capabilities, nil
}

// executionUnreachable classifies a failed Runtime read that the caller did NOT
// cancel. unreachable: the Runtime gave no response (connect error, reset, or no
// response within the read timeout, i.e. a hung or black-holed host), answered
// 404 (session gone), or a proxy answered 502/504 (a gateway that could not
// reach the Runtime). unknown (false): any other HTTP response, including 503
// (a healthy Runtime that is not ready answers 503).
func executionUnreachable(err error) bool {
	var httpErr *AIRuntimeHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case 404, 502, 504:
			return true
		}
		return false
	}
	return errors.Is(err, domain.ErrAIRuntimeUnavailable)
}

// DefaultExecutionProbeTimeout bounds the detached end-time probe read
// (AI_RUNTIME_PROBE_TIMEOUT). stream-service's probe client timeout must stay
// larger so the classification arrives (STREAM_EXECUTION_PROBE_TIMEOUT, 12s).
const DefaultExecutionProbeTimeout = 8 * time.Second

// recordExecutionEvidence stores API-held liveness evidence from this service's
// own Runtime read (never from a client): the first unreachable time, cleared on
// the next good read, and a terminal failed/ended phase, each scoped to the
// current generation. readCtx is the context the read ran with: a read the
// CALLER cancelled or timed out (readCtx.Err() != nil) proves nothing about the
// Runtime and records nothing. stream-service additionally re-probes at end time.
// A failed phase is reported to stream-service until it acknowledges it.
func (u *aiRuntimeControlUsecase) recordExecutionEvidence(readCtx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, state executioncontract.State, readErr error) {
	if session == nil || session.Metadata["execution_rescue"] != true {
		return
	}
	generation := identity.Generation
	patch := map[string]any{}
	since, _ := session.Metadata[executioncontract.MetaUnreachableSince].(string)
	sinceGen, _ := session.Metadata[executioncontract.MetaUnreachableGeneration].(string)
	currentSince := since != "" && sinceGen == generation
	failed := false
	switch {
	case readErr != nil:
		if readCtx.Err() == nil && executionUnreachable(readErr) && !currentSince {
			patch[executioncontract.MetaUnreachableSince] = u.clock().UTC().Format(time.RFC3339)
			patch[executioncontract.MetaUnreachableGeneration] = generation
		}
	default:
		if since != "" {
			patch[executioncontract.MetaUnreachableSince] = ""
			patch[executioncontract.MetaUnreachableGeneration] = ""
		}
		if state.Identity == identity && (state.Phase == executioncontract.Failed || state.Phase == executioncontract.Ended) {
			terminalGen, _ := session.Metadata[executioncontract.MetaTerminalGeneration].(string)
			if session.Metadata[executioncontract.MetaTerminalPhase] != string(state.Phase) || terminalGen != generation {
				patch[executioncontract.MetaTerminalPhase] = string(state.Phase)
				patch[executioncontract.MetaTerminalGeneration] = generation
			}
			failed = state.Phase == executioncontract.Failed
		}
	}
	ctx := context.WithoutCancel(readCtx)
	if len(patch) > 0 {
		if _, err := u.sessions.MergeRuntimeSessionMetadata(ctx, session.TenantID, session.StreamSessionID, patch); err != nil {
			u.logger.Warn("record execution evidence failed", "stream_session_id", session.StreamSessionID, "error", err)
			return
		}
	}
	if !failed || u.executionFailed == nil || session.Metadata[executioncontract.MetaFailedNotified] == generation {
		return
	}
	// Record-then-notify: the terminal evidence is stored above; the marker is
	// set only after stream-service accepted (or rejected as stale) the callback,
	// so a lost callback is retried on the next read.
	err := u.executionFailed.MarkRuntimeFailed(ctx, StreamRuntimeFailedNotification{
		TenantID: identity.TenantID, StreamSessionID: identity.BusinessSessionID,
		Generation: generation, Reason: "execution_failed",
	})
	if err != nil && !errors.Is(err, ErrStreamCallbackRejected) {
		u.logger.Warn("stream execution-failed notification failed", "stream_session_id", identity.BusinessSessionID, "error", err)
		return
	}
	if _, err := u.sessions.MergeRuntimeSessionMetadata(ctx, session.TenantID, session.StreamSessionID, map[string]any{executioncontract.MetaFailedNotified: generation}); err != nil {
		u.logger.Warn("record execution-failed marker failed", "stream_session_id", session.StreamSessionID, "error", err)
	}
}

// ProbeExecution is stream-service's end-time liveness check for a marked live
// stream. It reads the Runtime with a DETACHED context and its own timeout, so
// the answer never depends on any caller's request, records the evidence, and
// returns "alive", "dead" (terminal phase), "unreachable" or "unknown".
func (u *aiRuntimeControlUsecase) ProbeExecution(ctx context.Context, tenantID, streamSessionID string) (string, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return "", err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return "unknown", nil
	}
	client, ok := u.runtime().(RuntimeExecutionClient)
	if !ok {
		return "unknown", nil
	}
	detached := context.WithoutCancel(ctx)
	readCtx, cancel := context.WithTimeout(detached, u.probeTimeout)
	defer cancel()
	state, _, readErr := client.GetExecution(readCtx, identity.RuntimeSessionID)
	u.recordExecutionEvidence(detached, session, identity, state, readErr)
	switch {
	case readErr != nil && executionUnreachable(readErr):
		return "unreachable", nil
	case readErr != nil, state.Identity != identity:
		return "unknown", nil
	case state.Phase == executioncontract.Failed || state.Phase == executioncontract.Ended:
		return "dead", nil
	}
	return "alive", nil
}

// maxExpectedGenerationLength bounds caller-supplied ids before they reach a
// VARCHAR(255) column or create a permanent stale-generation row.
const maxExpectedGenerationLength = 128

// RequestExecutionCommand applies one C-RESCUE-CMD-001 rescue command. The
// caller pins the generation it saw; the durable record is claimed before the
// Runtime call and answers every retry of the same command_id.
func (u *aiRuntimeControlUsecase) RequestExecutionCommand(ctx context.Context, tenantID, streamSessionID, actorID, commandID string, command executioncontract.Command, requestedAt time.Time, expectedGeneration string) (executioncontract.CommandOutcome, bool, error) {
	return u.requestExecutionCommand(ctx, tenantID, streamSessionID, actorID, commandID, command, requestedAt, expectedGeneration, "", true)
}

// RequestSystemEnd is the Live Credit lease loop's end/emergency_end: actor
// system:live-credits with reason_code entitlement_exhausted (FLAG-018-1). The
// merchant-facing RequestExecutionCommand can never carry a reason.
func (u *aiRuntimeControlUsecase) RequestSystemEnd(ctx context.Context, tenantID, streamSessionID, commandID string, command executioncontract.Command, expectedGeneration string) (executioncontract.CommandOutcome, bool, error) {
	if command != executioncontract.End && command != executioncontract.EmergencyEnd {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: system reason applies to end or emergency_end only", domain.ErrValidation)
	}
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	// requested_at is the session's creation time (as for start): deterministic, so a
	// retry or a restart presents the identical intent for the same command_id.
	return u.requestExecutionCommand(ctx, tenantID, streamSessionID, executioncontract.SystemLiveCreditsActor, commandID, command, session.CreatedAt.UTC(), expectedGeneration, executioncontract.ReasonEntitlementExhausted, true)
}

// RequestScriptCompleteEnd ends the live after the AI host spoke its closing: an End from
// system:script-complete with no reason code, so the Runtime records a normal_end and the business
// state follows exactly as for a merchant End. The command id is deterministic, so a repeated
// closing event, a restart or a second replica applies it once.
func (u *aiRuntimeControlUsecase) RequestScriptCompleteEnd(ctx context.Context, tenantID, streamSessionID string) (executioncontract.CommandOutcome, bool, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	return u.requestExecutionCommand(ctx, tenantID, streamSessionID, executioncontract.SystemScriptCompleteActor,
		executioncontract.ScriptCompleteCommandID(identity), executioncontract.End,
		session.CreatedAt.UTC(), identity.Generation, "", true)
}

// RequestSupervisorEnd is the failure supervisor's fence (P0-FB-020): an emergency_end from
// system:failure-supervisor with no reason code and a deterministic command id, so speech and
// turns are hard-cancelled once. It does NOT couple business state: the supervisor has already
// failed (or is failing) the stream, and an ending(merchant_emergency_end) callback would
// contradict it. A repeat or a second replica replays the recorded outcome.
func (u *aiRuntimeControlUsecase) RequestSupervisorEnd(ctx context.Context, tenantID, streamSessionID, expectedGeneration string) (executioncontract.CommandOutcome, bool, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	pinned := identity
	pinned.Generation = expectedGeneration
	return u.requestExecutionCommand(ctx, tenantID, streamSessionID, executioncontract.SystemFailureSupervisorActor,
		executioncontract.SupervisorCommandID(pinned, executioncontract.EmergencyEnd), executioncontract.EmergencyEnd,
		session.CreatedAt.UTC(), expectedGeneration, "", false)
}

func (u *aiRuntimeControlUsecase) requestExecutionCommand(ctx context.Context, tenantID, streamSessionID, actorID, commandID string, command executioncontract.Command, requestedAt time.Time, expectedGeneration string, endReason executioncontract.ReasonCode, couple bool) (executioncontract.CommandOutcome, bool, error) {
	if !executioncontract.RescueCommand(command) {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: unsupported execution command", domain.ErrValidation)
	}
	actorID, commandID, expectedGeneration = strings.TrimSpace(actorID), strings.TrimSpace(commandID), strings.TrimSpace(expectedGeneration)
	if actorID == "" || commandID == "" || expectedGeneration == "" || requestedAt.IsZero() {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: actor, command_id, requested_at and expected_generation are required", domain.ErrValidation)
	}
	if utf8.RuneCountInString(expectedGeneration) > maxExpectedGenerationLength || utf8.RuneCountInString(commandID) > maxExpectedGenerationLength {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: command_id and expected_generation must be at most %d characters", domain.ErrValidation, maxExpectedGenerationLength)
	}
	store, ok := u.sessions.(domain.AIRuntimeExecutionCommandRepository)
	if !ok {
		// No durable audit, no command: never apply an unrecorded effect.
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeUnavailable
	}
	client, ok := u.runtime().(RuntimeExecutionClient)
	if !ok {
		return executioncontract.CommandOutcome{}, false, domain.ErrAIRuntimeUnavailable
	}
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	// Per-session gate: a TikTok/legacy or unmarked session has no rescue commands.
	if !u.p0RescueActive(ctx, tenantID, streamSessionID, session) {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: rescue commands are not enabled for this session", domain.ErrAIRuntimeInvalidTransition)
	}
	pinned := identity
	pinned.Generation = expectedGeneration
	// Postgres keeps microseconds; the bound intent must compare equal on retry.
	req := executioncontract.CommandRequest{Identity: pinned, CommandID: commandID, Command: command, ActorID: actorID, RequestedAt: requestedAt.UTC().Truncate(time.Microsecond), EndReason: endReason}
	if !req.ValidEndReason() {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: reason_code is not allowed for this command or actor", domain.ErrValidation)
	}
	record, err := store.ClaimExecutionCommand(ctx, req)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if !record.SameIntent(req) {
		return executioncontract.CommandOutcome{}, false, domain.ErrExecutionCommandConflict
	}
	if record.Outcome != nil {
		if err := store.MarkExecutionCommandReplayed(ctx, req.Identity, req.CommandID); err != nil {
			u.logger.Warn("execution command replay count not recorded", "command_id", req.CommandID, "error", err)
		}
		if couple {
			u.coupleBusinessState(ctx, client, *record.Outcome, true)
		}
		return *record.Outcome, true, nil
	}
	if pinned != identity {
		// A stale browser cannot reach the current execution.
		outcome := executioncontract.CommandOutcome{CommandRequest: req, Status: "rejected", ReasonCode: executioncontract.ReasonStaleGeneration, ResultAt: u.clock()}
		return u.recordOutcome(ctx, store, outcome, false)
	}
	outcome, replayed, err := client.RequestExecutionCommand(ctx, identity.RuntimeSessionID, req)
	if err != nil {
		var runtimeErr *AIRuntimeHTTPError
		if errors.As(err, &runtimeErr) && runtimeErr.StatusCode == 409 && strings.Contains(runtimeErr.Detail, string(executioncontract.ReasonDuplicateCommandConflict)) {
			return executioncontract.CommandOutcome{}, false, domain.ErrExecutionCommandConflict
		}
		// Unknown result: the row stays pending and a retry re-asks the Runtime.
		return executioncontract.CommandOutcome{}, false, err
	}
	if outcome.CommandRequest.Identity != req.Identity || outcome.CommandID != req.CommandID || outcome.Command != req.Command {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: uncorrelated command outcome", domain.ErrAIRuntimeUnavailable)
	}
	if outcome.Status != "applied" && outcome.Status != "rejected" {
		// accepted is never operator success and never a final record.
		return outcome, replayed, nil
	}
	if outcome.Status == "applied" && outcome.Effect != executioncontract.RescueEffects[command] {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: applied outcome without its contract effect", domain.ErrAIRuntimeUnavailable)
	}
	recorded, _, err := u.recordOutcome(ctx, store, outcome, replayed)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if couple {
		u.coupleBusinessState(ctx, client, recorded, false)
	}
	return recorded, replayed, nil
}

func (u *aiRuntimeControlUsecase) recordOutcome(ctx context.Context, store domain.AIRuntimeExecutionCommandRepository, outcome executioncontract.CommandOutcome, replayed bool) (executioncontract.CommandOutcome, bool, error) {
	record, err := store.RecordExecutionCommandOutcome(context.WithoutCancel(ctx), outcome, replayed)
	if err != nil {
		return executioncontract.CommandOutcome{}, false, err
	}
	if record.Outcome == nil {
		return executioncontract.CommandOutcome{}, false, fmt.Errorf("%w: command outcome not recorded", domain.ErrAIRuntimeUnavailable)
	}
	// A concurrent retry may have recorded first; the first record wins.
	return *record.Outcome, replayed, nil
}

// endingWatchLimit bounds the post-End watcher; ponytail: the watcher is lost
// on restart and GetExecution reconciliation covers it until 019/020 add
// durable terminal reconciliation.
var endingWatchLimit, endingWatchInterval = 10 * time.Minute, time.Second

// coupleBusinessState moves the business stream to ending only on Runtime
// ending evidence (C-RESCUE-CMD-001). Hold, Resume and Interrupt have none.
func (u *aiRuntimeControlUsecase) coupleBusinessState(ctx context.Context, client RuntimeExecutionClient, outcome executioncontract.CommandOutcome, replayed bool) {
	if outcome.Status != "applied" || u.executionEnding == nil {
		return
	}
	identity := outcome.CommandRequest.Identity
	switch outcome.Command {
	case executioncontract.EmergencyEnd:
		u.notifyExecutionEnding(ctx, identity, outcome.Command, outcome.AppliedEndReason)
	case executioncontract.End:
		if replayed {
			if state, _, err := client.GetExecution(ctx, identity.RuntimeSessionID); err == nil && state.Identity == identity &&
				(state.Phase == executioncontract.Ending || state.Phase == executioncontract.Ended) {
				u.notifyExecutionEnding(ctx, identity, outcome.Command, outcome.AppliedEndReason)
			}
			return
		}
		go u.watchEnding(context.WithoutCancel(ctx), client, identity, outcome.AppliedEndReason)
	}
}

func (u *aiRuntimeControlUsecase) watchEnding(ctx context.Context, client RuntimeExecutionClient, identity executioncontract.Identity, endReason executioncontract.ReasonCode) {
	ctx, cancel := context.WithTimeout(ctx, endingWatchLimit)
	defer cancel()
	ticker := time.NewTicker(endingWatchInterval)
	defer ticker.Stop()
	for {
		state, _, err := client.GetExecution(ctx, identity.RuntimeSessionID)
		switch {
		case err == nil && state.Identity != identity, err == nil && state.Phase == executioncontract.Failed:
			return
		case err == nil && (state.Phase == executioncontract.Ending || state.Phase == executioncontract.Ended):
			u.notifyExecutionEnding(ctx, identity, executioncontract.End, endReason)
			return
		}
		select {
		case <-ctx.Done():
			u.logger.Warn("execution ending not observed before watcher limit", "stream_session_id", identity.BusinessSessionID)
			return
		case <-ticker.C:
		}
	}
}

func (u *aiRuntimeControlUsecase) notifyExecutionEnding(ctx context.Context, identity executioncontract.Identity, command executioncontract.Command, endReason executioncontract.ReasonCode) {
	if u.executionEnding == nil {
		return
	}
	reason := executioncontract.ReasonNormalEnd
	switch {
	case endReason == executioncontract.ReasonEntitlementExhausted:
		reason = endReason
	case command == executioncontract.EmergencyEnd:
		reason = executioncontract.ReasonMerchantEmergencyEnd
	}
	err := u.executionEnding.MarkExecutionEnding(context.WithoutCancel(ctx), StreamExecutionEndingNotification{
		TenantID: identity.TenantID, StreamSessionID: identity.BusinessSessionID, Generation: identity.Generation, Reason: string(reason),
	})
	if err != nil {
		u.logger.Warn("stream execution-ending notification failed", "stream_session_id", identity.BusinessSessionID, "error", err)
	}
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
	// P0-FB-018 start gate (LIVE_CREDIT_ENFORCEMENT, default off: leaseGate is nil and
	// nothing here runs). The gate itself skips when this execution already has a live lease
	// loop; a retried start with no loop (restart, loop ended) takes a lease again.
	if u.leaseGate != nil {
		if err := u.leaseGate.BeforeStart(ctx, identity, caps); err != nil {
			return executioncontract.CommandOutcome{}, false, err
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
