package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-020: the supervisor's fence command (RequestSupervisorEnd).

func TestSupervisorEndFencesOnceWithItsOwnActorAndNoReason(t *testing.T) {
	control, runtime, repo, ending, id := rescueFixture(t, rescueCaps...)
	first, replayed, err := control.RequestSupervisorEnd(context.Background(), id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil || replayed || first.Status != "applied" || first.Effect != executioncontract.RescueEffects[executioncontract.EmergencyEnd] {
		t.Fatalf("fence: %+v %v %v", first, replayed, err)
	}
	if len(runtime.calls) != 1 {
		t.Fatalf("calls = %d", len(runtime.calls))
	}
	call := runtime.calls[0]
	if call.ActorID != executioncontract.SystemFailureSupervisorActor || call.Command != executioncontract.EmergencyEnd || call.EndReason != "" ||
		call.CommandID != executioncontract.SupervisorCommandID(id, executioncontract.EmergencyEnd) {
		t.Fatalf("the fence must be the supervisor's own deterministic command with no reason: %+v", call)
	}
	// a restart or a second replica replays the recorded outcome; the Runtime is not asked again
	again, replayed, err := control.RequestSupervisorEnd(context.Background(), id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil || !replayed || again.Status != "applied" || runtime.callCount() != 1 {
		t.Fatalf("replay: %+v %v %v calls=%d", again, replayed, err, runtime.callCount())
	}
	if repo.records[commandKey(id, executioncontract.SupervisorCommandID(id, executioncontract.EmergencyEnd))] == nil {
		t.Fatal("the fence must be durably recorded before it is applied")
	}
	// the business stream is failed by the supervisor, never moved to ending(merchant_emergency_end)
	if got := ending.snapshot(); len(got) != 0 {
		t.Fatalf("the supervisor fence must not couple business state: %+v", got)
	}
}

func TestSupervisorEndDoesNotAffectTheLiveCreditOrMerchantEnds(t *testing.T) {
	control, runtime, _, ending, id := rescueFixture(t, rescueCaps...)
	// a merchant emergency end still couples business state
	if _, _, err := send(control, id, "em-1", executioncontract.EmergencyEnd, id.Generation); err != nil {
		t.Fatal(err)
	}
	if len(ending.snapshot()) != 1 {
		t.Fatalf("the merchant path must be unchanged: %+v", ending.snapshot())
	}
	// the supervisor id never equals the live credit one
	if executioncontract.SupervisorCommandID(id, executioncontract.EmergencyEnd) == executioncontract.LiveCreditCommandID(id, executioncontract.EmergencyEnd) {
		t.Fatal("ids must not collide")
	}
	// after the merchant ended the execution, the Runtime rejects the supervisor fence durably and truthfully
	runtime.setPhase(executioncontract.Ended)
	out, _, err := control.RequestSupervisorEnd(context.Background(), id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil || out.Status != "rejected" || out.ReasonCode != executioncontract.ReasonAlreadyTerminal {
		t.Fatalf("a fence on a terminal execution is a typed rejection: %+v %v", out, err)
	}
}

func TestSupervisorEndStaleGenerationAndMissingRescueAreRefusedWithoutACommand(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	out, _, err := control.RequestSupervisorEnd(context.Background(), id.TenantID, id.BusinessSessionID, "an-older-generation")
	if err != nil || out.Status != "rejected" || out.ReasonCode != executioncontract.ReasonStaleGeneration || runtime.callCount() != 0 {
		t.Fatalf("a stale generation must be rejected locally: %+v %v calls=%d", out, err, runtime.callCount())
	}
	// a session without the rescue switch has no command to send
	control2, runtime2, repo2, _, id2 := rescueFixture(t, rescueCaps...)
	repo2.memoryRuntimeControlRepo.session.Metadata["execution_rescue"] = false
	if _, _, err := control2.RequestSupervisorEnd(context.Background(), id2.TenantID, id2.BusinessSessionID, id2.Generation); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || runtime2.callCount() != 0 {
		t.Fatalf("no rescue switch: %v calls=%d", err, runtime2.callCount())
	}
}
