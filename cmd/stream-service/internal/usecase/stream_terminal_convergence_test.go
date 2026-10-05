package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func convergenceReq(session *domain.StreamSession, outcome, reason string) domain.TerminalConvergence {
	id := executioncontract.Identity{TenantID: session.TenantID, BusinessSessionID: session.ID, RuntimeSessionID: "rt-1", Generation: "gen-1"}
	r := domain.TerminalConvergence{Generation: "gen-1", TerminalRecordID: executioncontract.TerminalRecordID(id), Outcome: outcome,
		ReasonCode: reason, TerminalAt: time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)}
	if outcome == "FAILED" {
		r.FailureClass = "runtime_lost"
	}
	return r
}

func convergenceUC(t *testing.T, from domain.StreamStatus) (*gatedRepo, *recordingPublisher, domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	repo, publisher, _, uc, session := newRescueUsecaseOpts(t, rescueReadiness(), from, Options{BusinessConvergenceEnabled: true})
	return repo, publisher, uc, session
}

func TestConvergeTerminalMapsEachOutcome(t *testing.T) {
	cases := []struct {
		name          string
		from          domain.StreamStatus
		outcome, why  string
		want          domain.StreamStatus
		event         string
		wantFailure   string
		wantCancelWhy string
	}{
		{"normal end", domain.StatusEnding, "ENDED", "normal_end", domain.StatusEnded, domain.EventSessionEnded, "", ""},
		{"emergency end is ENDED not FAILED", domain.StatusEnding, "ENDED", "merchant_emergency_end", domain.StatusEnded, domain.EventSessionEnded, "", ""},
		{"entitlement exhausted from live", domain.StatusLive, "ENDED", "entitlement_exhausted", domain.StatusEnded, domain.EventSessionEnded, "", ""},
		{"pre-live cancel from preparing", domain.StatusPreparing, "CANCELED", "pre_live_cancel", domain.StatusCanceled, domain.EventSessionCanceled, "", "pre_live_cancel"},
		{"pre-live cancel from ready", domain.StatusReady, "CANCELED", "pre_live_cancel", domain.StatusCanceled, domain.EventSessionCanceled, "", "pre_live_cancel"},
		{"pre-live cancel via ending", domain.StatusEnding, "CANCELED", "pre_live_cancel", domain.StatusCanceled, domain.EventSessionCanceled, "", "pre_live_cancel"},
		{"failure from live", domain.StatusLive, "FAILED", "execution_failed", domain.StatusFailed, domain.EventSessionFailed, "execution_failed:runtime_lost", ""},
		{"failure while ending", domain.StatusEnding, "FAILED", "execution_failed", domain.StatusFailed, domain.EventSessionFailed, "execution_failed:runtime_lost", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, publisher, uc, session := convergenceUC(t, tc.from)
			got, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, tc.outcome, tc.why))
			if err != nil || got.Status != tc.want || lastEvent(publisher) != tc.event || got.FailureReason != tc.wantFailure || got.CancellationReason != tc.wantCancelWhy {
				t.Fatalf("got %+v err=%v event=%s", got, err, lastEvent(publisher))
			}
			if tc.want == domain.StatusEnded && got.ActualEndAt == nil {
				t.Fatal("ENDED must record actual_end_at")
			}
			// Replay of the same record: success, same row, no second event.
			events := len(publisher.events)
			again, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, tc.outcome, tc.why))
			if err != nil || again.Status != tc.want || len(publisher.events) != events {
				t.Fatalf("replay: %+v err=%v events %d -> %d", again, err, events, len(publisher.events))
			}
		})
	}
}

func TestConvergeTerminalNeverRewritesATerminalRow(t *testing.T) {
	cases := []struct {
		name         string
		from         domain.StreamStatus
		outcome, why string
	}{
		{"late success cannot erase FAILED", domain.StatusFailed, "ENDED", "normal_end"},
		{"late emergency end cannot erase FAILED", domain.StatusFailed, "ENDED", "merchant_emergency_end"},
		{"late failure cannot rewrite ENDED", domain.StatusEnded, "FAILED", "execution_failed"},
		{"cancel cannot rewrite ENDED", domain.StatusEnded, "CANCELED", "pre_live_cancel"},
		{"end cannot rewrite CANCELED", domain.StatusCanceled, "ENDED", "normal_end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, publisher, uc, session := convergenceUC(t, tc.from)
			_, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, tc.outcome, tc.why))
			if !errors.Is(err, domain.ErrInvalidStatusTransition) || repo.sessions[session.ID].Status != tc.from || len(publisher.events) != 0 {
				t.Fatalf("err=%v status=%s events=%d", err, repo.sessions[session.ID].Status, len(publisher.events))
			}
		})
	}
}

func TestConvergeTerminalPreLiveCancelNeedsAStreamThatNeverWentLive(t *testing.T) {
	repo, publisher, uc, session := convergenceUC(t, domain.StatusEnding)
	live := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	repo.readiness.ActualStartAt = &live
	if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, "CANCELED", "pre_live_cancel")); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("a stream that went live must not become CANCELED: %v", err)
	}
	req := convergenceReq(session, "CANCELED", "pre_live_cancel")
	req.FirstAIBroadcast = true
	if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("first_ai_broadcast: %v", err)
	}
	for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
		repo.sessions[session.ID].Status = from
		repo.readiness.ActualStartAt = nil
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, "CANCELED", "pre_live_cancel")); !errors.Is(err, domain.ErrInvalidStatusTransition) {
			t.Fatalf("cancel from %s: %v", from, err)
		}
	}
	if len(publisher.events) != 0 {
		t.Fatal("rejected cancels published")
	}
}

func TestConvergeTerminalFences(t *testing.T) {
	t.Run("stale generation", func(t *testing.T) {
		repo, _, uc, session := convergenceUC(t, domain.StatusEnding)
		req := convergenceReq(session, "ENDED", "normal_end")
		// A self-consistent record of an older generation: only the generation fence rejects it.
		req.Generation = "gen-0"
		req.TerminalRecordID = executioncontract.TerminalRecordID(executioncontract.Identity{TenantID: session.TenantID, BusinessSessionID: session.ID, RuntimeSessionID: "rt-1", Generation: "gen-0"})
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req); !errors.Is(err, domain.ErrStaleRuntimeGeneration) || repo.sessions[session.ID].Status != domain.StatusEnding {
			t.Fatalf("%v", err)
		}
	})
	t.Run("record id of another runtime session", func(t *testing.T) {
		repo, _, uc, session := convergenceUC(t, domain.StatusEnding)
		req := convergenceReq(session, "ENDED", "normal_end")
		req.TerminalRecordID = executioncontract.TerminalRecordID(executioncontract.Identity{TenantID: session.TenantID, BusinessSessionID: session.ID, RuntimeSessionID: "rt-other", Generation: "gen-1"})
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req); !errors.Is(err, domain.ErrStaleRuntimeGeneration) || repo.sessions[session.ID].Status != domain.StatusEnding {
			t.Fatalf("%v", err)
		}
	})
	t.Run("legacy stream is never touched", func(t *testing.T) {
		_, _, _, uc, session := newRescueUsecaseOpts(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.StatusEnding, Options{BusinessConvergenceEnabled: true})
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, "ENDED", "normal_end")); !errors.Is(err, domain.ErrInvalidStatusTransition) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("default off", func(t *testing.T) {
		repo, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusEnding)
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, "ENDED", "normal_end")); !errors.Is(err, domain.ErrBusinessConvergenceDisabled) ||
			repo.sessions[session.ID].Status != domain.StatusEnding || len(publisher.events) != 0 {
			t.Fatalf("%v", err)
		}
	})
}

func TestConvergeTerminalRejectsInconsistentOutcomeReason(t *testing.T) {
	for _, tc := range [][2]string{{"ENDED", "execution_failed"}, {"FAILED", "normal_end"}, {"CANCELED", "normal_end"}, {"ENDED", "pre_live_cancel"}, {"DONE", "normal_end"}, {"ENDED", ""}} {
		_, _, uc, session := convergenceUC(t, domain.StatusEnding)
		if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, convergenceReq(session, tc[0], tc[1])); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%v: %v", tc, err)
		}
	}
	_, _, uc, session := convergenceUC(t, domain.StatusEnding)
	req := convergenceReq(session, "FAILED", "execution_failed")
	req.FailureClass = ""
	if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("failed without class: %v", err)
	}
}

// ApplyTerminalEvidence for the in-memory gated repository: same contract as the Postgres one.
func (r *gatedRepo) ApplyTerminalEvidence(_ context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, bool, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, false, domain.ErrSessionNotFound
	}
	if _, err := check(session.Status, r.readiness); !errors.Is(err, domain.ErrTerminalAlreadyConverged) {
		return nil, false, err
	}
	for _, e := range r.events {
		if e.SessionID == sessionID && e.ToStatus == to && e.Metadata["terminal_record_id"] == patch.Metadata["terminal_record_id"] {
			return cloneSession(session), false, nil
		}
	}
	if patch.ActualEndAt != nil && to != domain.StatusCanceled {
		end := patch.ActualEndAt.UTC()
		session.ActualEndAt = &end
	}
	if to == domain.StatusFailed && patch.FailureReason != "" {
		session.FailureReason = patch.FailureReason
	}
	r.events = append(r.events, &domain.StatusEvent{SessionID: sessionID, TenantID: tenantID, FromStatus: to, ToStatus: to, Reason: patch.Reason, Metadata: patch.Metadata, OccurredAt: patch.OccurredAt})
	return cloneSession(session), true, nil
}

// A row that reached the same status through another path (runtime-failed callback, CompleteSession)
// still gets this record's failure class, durable terminal time and identity, exactly once.
func TestConvergeTerminalAppliesDetailsToARowThatAlreadyReachedTheStatus(t *testing.T) {
	early := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		status       domain.StreamStatus
		outcome, why string
		failure      string
	}{
		{"FAILED by the runtime-failed callback", domain.StatusFailed, "FAILED", "execution_failed", "execution_failed"},
		{"ENDED by another path", domain.StatusEnded, "ENDED", "normal_end", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, publisher, uc, session := convergenceUC(t, tc.status)
			repo.sessions[session.ID].FailureReason, repo.sessions[session.ID].ActualEndAt = tc.failure, &early
			req := convergenceReq(session, tc.outcome, tc.why)
			got, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req)
			if err != nil || got.Status != tc.status || got.ActualEndAt == nil || !got.ActualEndAt.Equal(req.TerminalAt) {
				t.Fatalf("details not applied: %+v err=%v", got, err)
			}
			if tc.outcome == "FAILED" && got.FailureReason != "execution_failed:runtime_lost" {
				t.Fatalf("failure reason %q", got.FailureReason)
			}
			recorded := func() int {
				n := 0
				for _, e := range repo.events {
					if e.Metadata["terminal_record_id"] == req.TerminalRecordID {
						n++
					}
				}
				return n
			}
			if recorded() != 1 || len(publisher.events) != 0 {
				t.Fatalf("record identity events=%d lifecycle events=%d", recorded(), len(publisher.events))
			}
			if _, err := uc.ConvergeTerminal(context.Background(), session.TenantID, session.ID, req); err != nil || recorded() != 1 {
				t.Fatalf("replay must not record twice: %v events=%d", err, recorded())
			}
		})
	}
}

// Adding ending -> canceled to CanTransition is for the convergence route only: the legacy owner
// CancelSession keeps its explicit from-list and still refuses an ending stream (legacy and P0 alike).
func TestLegacyCancelSessionStillRejectsAnEndingStream(t *testing.T) {
	for name, readiness := range map[string]domain.RuntimeReadiness{"legacy": {CatalogPreparationMode: "legacy"}, "p0": rescueReadiness()} {
		t.Run(name, func(t *testing.T) {
			repo, publisher, _, uc, session := newRescueUsecaseOpts(t, readiness, domain.StatusEnding, Options{BusinessConvergenceEnabled: true})
			if _, err := uc.CancelSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrInvalidStatusTransition) ||
				repo.sessions[session.ID].Status != domain.StatusEnding || len(publisher.events) != 0 {
				t.Fatalf("err=%v status=%s", err, repo.sessions[session.ID].Status)
			}
		})
	}
}
