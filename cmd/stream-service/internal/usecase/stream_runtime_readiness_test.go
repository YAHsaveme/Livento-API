package usecase

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// The shared memoryRepo double is legacy-classified, matching every existing
// lifecycle test. gatedRepo supplies explicit server-owned readiness.
func (r *memoryRepo) TransitionWithRuntimeReadiness(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, error) {
	return r.transitionWithReadiness(ctx, tenantID, sessionID, to, patch, check, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"})
}

func (r *memoryRepo) GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, domain.RuntimeReadiness, error) {
	session, err := r.GetSession(ctx, tenantID, sessionID)
	return session, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, err
}

func (r *gatedRepo) GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, domain.RuntimeReadiness, error) {
	session, err := r.GetSession(ctx, tenantID, sessionID)
	return session, r.readiness, err
}

func (r *memoryRepo) transitionWithReadiness(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck, readiness domain.RuntimeReadiness) (*domain.StreamSession, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	evidence, err := check(session.Status, readiness)
	if err != nil {
		return nil, err
	}
	metadata := maps.Clone(patch.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	maps.Copy(metadata, evidence)
	patch.Metadata = metadata
	return r.TransitionSession(ctx, tenantID, sessionID, []domain.StreamStatus{session.Status}, to, patch)
}

type gatedRepo struct {
	*memoryRepo
	readiness domain.RuntimeReadiness
}

func (r *gatedRepo) TransitionWithRuntimeReadiness(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, error) {
	return r.transitionWithReadiness(ctx, tenantID, sessionID, to, patch, check, r.readiness)
}

func p0Readiness(bound bool) domain.RuntimeReadiness {
	metadata := map[string]any{"execution_contract": executioncontract.Version, "execution_generation": "gen-1"}
	if bound {
		metadata[executioncontract.MerchantBindingKey] = map[string]any{"generation": "gen-1", "runtime_session_id": "rt-1"}
	}
	return domain.RuntimeReadiness{
		CatalogPreparationMode: "merchant_preparation_required",
		RuntimeID:              "gen-1", RuntimeStatus: "active", RuntimeSessionID: "rt-1", RuntimeMetadata: metadata,
	}
}

func newGatedUsecase(t *testing.T, readiness domain.RuntimeReadiness) (*gatedRepo, domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || session.Status != domain.StatusPreparing {
		t.Fatalf("StartSession: %v %v", session, err)
	}
	return repo, uc, session
}

func TestFIND1OwnerCannotForceP0ReadyWithoutEvidence(t *testing.T) {
	for name, readiness := range map[string]domain.RuntimeReadiness{
		"unbound":             p0Readiness(false),
		"no runtime":          {CatalogPreparationMode: "merchant_preparation_required"},
		"unknown mode":        {CatalogPreparationMode: ""},
		"forged binding only": {CatalogPreparationMode: "merchant_preparation_required", RuntimeMetadata: p0Readiness(true).RuntimeMetadata},
	} {
		t.Run(name, func(t *testing.T) {
			repo, uc, session := newGatedUsecase(t, readiness)
			_, err := uc.MarkReady(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{
				Metadata: map[string]any{"execution_generation": "gen-1", "p0_execution_contract": executioncontract.Version},
			})
			if !errors.Is(err, domain.ErrReadinessEvidenceRequired) {
				t.Fatalf("MarkReady error = %v", err)
			}
			if repo.sessions[session.ID].Status != domain.StatusPreparing {
				t.Fatalf("status = %s", repo.sessions[session.ID].Status)
			}
		})
	}
}

func TestFIND1P0ReadyAndGoLiveRequireCurrentBoundGeneration(t *testing.T) {
	repo, uc, session := newGatedUsecase(t, p0Readiness(true))
	if _, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("P0 preparing -> live bypassed readiness: %v", err)
	}
	ready, err := uc.MarkReady(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || ready.Status != domain.StatusReady {
		t.Fatalf("bound P0 MarkReady: %v %v", ready, err)
	}
	if last := repo.events[len(repo.events)-1]; last.Metadata["runtime_generation"] != "gen-1" {
		t.Fatalf("READY event lacks verified generation: %#v", last.Metadata)
	}
	repo.readiness.RuntimeStatus = "stopped"
	if _, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrReadinessEvidenceRequired) {
		t.Fatalf("stopped runtime went live: %v", err)
	}
	repo.readiness = p0Readiness(true)
	live, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || live.Status != domain.StatusLive {
		t.Fatalf("GoLive: %v %v", live, err)
	}
}

func TestFIND1RuntimeReadyCallbackIsFencedToCurrentGeneration(t *testing.T) {
	repo, uc, session := newGatedUsecase(t, p0Readiness(true))
	for _, stale := range []domain.RuntimeCallback{{Generation: "gen-0", AISessionID: "rt-1"}, {Generation: "gen-1", AISessionID: "rt-0"}} {
		if _, err := uc.ConfirmRuntimeReady(context.Background(), session.TenantID, session.ID, stale); !errors.Is(err, domain.ErrStaleRuntimeGeneration) {
			t.Fatalf("stale callback %+v: %v", stale, err)
		}
	}
	current := domain.RuntimeCallback{Generation: "gen-1", AISessionID: "rt-1"}
	if ready, err := uc.ConfirmRuntimeReady(context.Background(), session.TenantID, session.ID, current); err != nil || ready.Status != domain.StatusReady {
		t.Fatalf("current callback: %v %v", ready, err)
	}
	// Redelivery is an idempotent no-op transition; a stale replay stays stale.
	if _, err := uc.ConfirmRuntimeReady(context.Background(), session.TenantID, session.ID, current); !errors.Is(err, domain.ErrInvalidStatusTransition) || errors.Is(err, domain.ErrStaleRuntimeGeneration) {
		t.Fatalf("duplicate callback: %v", err)
	}
	if _, err := uc.ConfirmRuntimeReady(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-0"}); !errors.Is(err, domain.ErrStaleRuntimeGeneration) {
		t.Fatalf("stale replay after READY: %v", err)
	}
	if repo.sessions[session.ID].Status != domain.StatusReady {
		t.Fatalf("status = %s", repo.sessions[session.ID].Status)
	}
}

func TestFIND1RuntimeFailureCallbackCannotFailAnotherGeneration(t *testing.T) {
	_, uc, session := newGatedUsecase(t, p0Readiness(false))
	for _, stale := range []string{"gen-0", ""} {
		if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: stale}); !errors.Is(err, domain.ErrStaleRuntimeGeneration) {
			t.Fatalf("failure for %q against active gen-1: %v", stale, err)
		}
	}
	failed, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "runtime crashed"})
	if err != nil || failed.Status != domain.StatusFailed || failed.FailureReason != "runtime crashed" {
		t.Fatalf("current failure: %v %v", failed, err)
	}

	// A start that never produced a runtime reports without a generation.
	_, uc, session = newGatedUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "merchant_preparation_required"})
	if failed, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Reason: "runtime unavailable"}); err != nil || failed.Status != domain.StatusFailed {
		t.Fatalf("pre-runtime failure: %v %v", failed, err)
	}
}

func TestFIND1LatePrepareFailureCannotFailReadyOrLiveP0Stream(t *testing.T) {
	repo, uc, session := newGatedUsecase(t, p0Readiness(true))
	if _, err := uc.MarkReady(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	// Operator stopped the AI; a redelivered prepare event then reports the
	// stopped runtime's own generation.
	repo.readiness.RuntimeStatus = "stopped"
	for _, from := range []domain.StreamStatus{domain.StatusReady, domain.StatusLive} {
		repo.sessions[session.ID].Status = from
		if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1"}); !errors.Is(err, domain.ErrInvalidStatusTransition) {
			t.Fatalf("late failure moved %s P0 stream: %v", from, err)
		}
		if repo.sessions[session.ID].Status != from {
			t.Fatalf("status = %s, want %s", repo.sessions[session.ID].Status, from)
		}
	}
}

func TestFIND1LegacyReadinessTransitionsUnchanged(t *testing.T) {
	_, uc, session := newGatedUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"})
	if live, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); err != nil || live.Status != domain.StatusLive {
		t.Fatalf("legacy preparing -> live: %v %v", live, err)
	}
	_, uc, session = newGatedUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"})
	if ready, err := uc.ConfirmRuntimeReady(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{AISessionID: "any"}); err != nil || ready.Status != domain.StatusReady {
		t.Fatalf("legacy callback: %v %v", ready, err)
	}
	if failed, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{}); err != nil || failed.Status != domain.StatusFailed {
		t.Fatalf("legacy failure: %v %v", failed, err)
	}
}
