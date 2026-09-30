package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P0-FB-016 business coupling: Hold is not business pause, and End /
// Emergency End reach ending (never failed) only on Runtime evidence.
func newRescueUsecase(t *testing.T, readiness domain.RuntimeReadiness, status domain.StreamStatus) (*gatedRepo, *recordingPublisher, *recordingEngine, domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	publisher, engine := &recordingPublisher{}, &recordingEngine{}
	uc := NewStreamUsecase(repo, publisher, engine, Options{Clock: fixedClock{now: now}})
	session := mustCreateSession(t, uc, now)
	repo.sessions[session.ID].Status = status
	publisher.events = nil
	return repo, publisher, engine, uc, repo.sessions[session.ID]
}

func lastEvent(p *recordingPublisher) string {
	if len(p.events) == 0 {
		return ""
	}
	return p.events[len(p.events)-1].EventType
}

func TestEndFromExecutionMovesP0LiveToEndingOnCurrentGeneration(t *testing.T) {
	for _, reason := range []string{"normal_end", "merchant_emergency_end"} {
		for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
			_, publisher, _, uc, session := newRescueUsecase(t, p0Readiness(true), from)
			ended, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: reason})
			if err != nil || ended.Status != domain.StatusEnding || lastEvent(publisher) != domain.EventSessionStopRequested {
				t.Fatalf("%s from %s: %+v %v %s", reason, from, ended, err, lastEvent(publisher))
			}
		}
	}
}

func TestEndFromExecutionRejectsStaleLegacyAndUnknownReason(t *testing.T) {
	cases := map[string]struct {
		readiness domain.RuntimeReadiness
		callback  domain.RuntimeCallback
		want      error
	}{
		"stale generation": {p0Readiness(true), domain.RuntimeCallback{Generation: "gen-0", Reason: "normal_end"}, domain.ErrStaleRuntimeGeneration},
		"no generation":    {p0Readiness(true), domain.RuntimeCallback{Reason: "normal_end"}, domain.ErrStaleRuntimeGeneration},
		"legacy":           {domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"}, domain.ErrInvalidStatusTransition},
		"unknown reason":   {p0Readiness(true), domain.RuntimeCallback{Generation: "gen-1", Reason: "execution_failed"}, domain.ErrValidation},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo, publisher, _, uc, session := newRescueUsecase(t, tc.readiness, domain.StatusLive)
			_, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, tc.callback)
			if !errors.Is(err, tc.want) || repo.sessions[session.ID].Status != domain.StatusLive || len(publisher.events) != 0 {
				t.Fatalf("err=%v status=%s events=%d", err, repo.sessions[session.ID].Status, len(publisher.events))
			}
		})
	}
}

func TestEndFromExecutionAlreadyEndingIsNotAReplayedTransition(t *testing.T) {
	_, publisher, _, uc, session := newRescueUsecase(t, p0Readiness(true), domain.StatusEnding)
	if _, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"}); !errors.Is(err, domain.ErrInvalidStatusTransition) || len(publisher.events) != 0 {
		t.Fatalf("second ending must not republish: %v", err)
	}
}

// F1: switch off (default) or a non-Facebook stream leaves pause and emergency
// stop exactly as legacy, even when the stream is P0-classified.
func TestP0RescueRoutingOffOrTikTokKeepsLegacyPauseAndEmergencyStop(t *testing.T) {
	for name, tc := range map[string]struct{ env, platform string }{"switch off": {"", "facebook"}, "tiktok": {"1", "tiktok"}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LIVENTO_P0_RESCUE_COMMANDS", tc.env)
			readiness := p0Readiness(true)
			readiness.Platform = tc.platform
			_, _, _, uc, session := newRescueUsecase(t, readiness, domain.StatusLive)
			if paused, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); err != nil || paused.Status != domain.StatusPaused {
				t.Fatalf("pause: %+v %v", paused, err)
			}
			_, _, engine, uc, session := newRescueUsecase(t, readiness, domain.StatusLive)
			failed, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", domain.EmergencyStopSessionRequest{Reason: "x"})
			if err != nil || failed.Status != domain.StatusFailed || len(engine.terminated) != 1 {
				t.Fatalf("emergency: %+v %v", failed, err)
			}
		})
	}
}

func TestP0BusinessPauseRejectedLegacyPauseUnchanged(t *testing.T) {
	t.Setenv("LIVENTO_P0_RESCUE_COMMANDS", "1")
	repo, publisher, _, uc, session := newRescueUsecase(t, p0Readiness(true), domain.StatusLive)
	if _, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, ErrBusinessPauseUnavailable) {
		t.Fatalf("P0 pause: %v", err)
	}
	if repo.sessions[session.ID].Status != domain.StatusLive || len(publisher.events) != 0 {
		t.Fatal("P0 pause changed business state")
	}
	_, _, _, uc, session = newRescueUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.StatusLive)
	paused, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || paused.Status != domain.StatusPaused {
		t.Fatalf("legacy pause: %+v %v", paused, err)
	}
}

func TestP0EmergencyStopEndsNeverFailsLegacyStillFails(t *testing.T) {
	t.Setenv("LIVENTO_P0_RESCUE_COMMANDS", "1")
	req := domain.EmergencyStopSessionRequest{Reason: "operator emergency"}
	_, publisher, _, uc, session := newRescueUsecase(t, p0Readiness(true), domain.StatusLive)
	stopped, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || stopped.Status != domain.StatusEnding || stopped.FailureReason != "" || lastEvent(publisher) != domain.EventSessionStopRequested {
		t.Fatalf("P0 emergency: %+v %v", stopped, err)
	}
	again, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || again.Status != domain.StatusEnding {
		t.Fatalf("P0 emergency retry: %+v %v", again, err)
	}
	_, _, engine, uc, session := newRescueUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.StatusLive)
	failed, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || failed.Status != domain.StatusFailed || len(engine.terminated) != 1 {
		t.Fatalf("legacy emergency: %+v %v", failed, err)
	}
}
