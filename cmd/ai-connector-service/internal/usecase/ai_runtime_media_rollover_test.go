package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type failingMediaMetadataRepo struct {
	*memoryRuntimeControlRepo
	fail bool
}

func (r *failingMediaMetadataRepo) MergeRuntimeSessionMetadata(ctx context.Context, tenant, session string, patch map[string]any) (*domain.AIRuntimeSession, error) {
	if r.fail {
		return nil, errors.New("metadata unavailable")
	}
	return r.memoryRuntimeControlRepo.MergeRuntimeSessionMetadata(ctx, tenant, session, patch)
}

func TestSubmitMediaSourceRenewalReplaysAfterMetadataFailure(t *testing.T) {
	control, provider, repo, id := mediaFixture()
	in := readyInput(id)
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); err != nil {
		t.Fatal(err)
	}
	original := repo.session.Metadata[executioncontract.MediaReadinessKey].(map[string]any)
	firstRecorded := original["recorded_at"]
	failedRepo := &failingMediaMetadataRepo{memoryRuntimeControlRepo: repo, fail: true}
	control.sessions = failedRepo
	in.SourceID = "lk:room/avatar/v2+a2"
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); err == nil {
		t.Fatal("metadata failure acknowledged as success")
	}
	if provider.state.MediaReadiness.SourceID != in.SourceID || original["source_id"] == in.SourceID || len(provider.applied) != 2 {
		t.Fatal("fixture did not model Runtime apply followed by failed D6 merge")
	}
	failedRepo.fail = false
	result, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in)
	if err != nil || result.Status != "replayed" || len(provider.applied) != 2 {
		t.Fatalf("retry: %+v %v", result, err)
	}
	media := repo.session.Metadata[executioncontract.MediaReadinessKey].(map[string]any)
	if media["source_id"] != in.SourceID || media["recorded_at"] != firstRecorded || media["egress_id"] != "EG_1" {
		t.Fatalf("renewed D6 = %v", media)
	}
	provider.state.StartCommandID, provider.state.OpeningTurnID, provider.state.Phase = "start", "opening", executioncontract.Warming
	first := in
	first.Kind, first.OpeningTurnID, first.MediaUtteranceID, first.MediaEvidenceID = executioncontract.FirstAIBroadcast, "opening", "utterance", "me:1"
	old := first
	old.SourceID = "lk:room/avatar/v+a"
	var rejected *MediaEvidenceError
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, old); !errors.As(err, &rejected) || rejected.Code != "uncorrelated_media" {
		t.Fatalf("old source evidence: %v", err)
	}
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, first); err != nil || !provider.state.FirstBroadcast {
		t.Fatalf("renewed source evidence: %v", err)
	}
}

func TestSubmitMediaSourceRenewalRefusesAfterStartIntent(t *testing.T) {
	control, provider, repo, id := mediaFixture()
	in := readyInput(id)
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); err != nil {
		t.Fatal(err)
	}
	provider.state.StartCommandID = "start" // still READY while opening is being prepared
	in.SourceID = "lk:room/avatar/v2+a2"
	var rejected *MediaEvidenceError
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.As(err, &rejected) || rejected.Code != "invalid_lifecycle_state" {
		t.Fatalf("late renewal: %v", err)
	}
	if len(provider.applied) != 1 || repo.session.Metadata[executioncontract.MediaReadinessKey].(map[string]any)["source_id"] != "lk:room/avatar/v+a" {
		t.Fatal("late renewal changed persisted readiness")
	}
}
