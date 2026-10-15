package usecase

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"testing"
)

type partAuthoring struct {
	*generationAuthoring
	calls int
}

func (a *partAuthoring) RegenerateMerchantPart(_ context.Context, _ string, _ string, _ int, req map[string]any) (map[string]any, error) {
	a.calls++
	return map[string]any{"workflow_id": "part-job"}, nil
}
func (a *partAuthoring) GetMerchantPartWorkflow(context.Context, string, string, string) (map[string]any, error) {
	return map[string]any{"status": "completed"}, nil
}
func (r *memoryRuntimeControlRepo) ReserveMerchantPartGeneration(_ context.Context, _, _, setID, key string, limit int) (bool, error) {
	meta := r.session.Metadata
	prep, _ := meta["merchant_preparation"].(map[string]any)
	if prep["script_set_id"] != setID {
		return false, nil
	}
	rec, _ := meta["merchant_part_generation_budget"].(map[string]any)
	used, _ := rec["used"].(int)
	keys, _ := rec["keys"].(map[string]bool)
	if keys[key] {
		return true, nil
	}
	if used >= limit {
		return false, nil
	}
	if keys == nil {
		keys = map[string]bool{}
	}
	keys[key] = true
	meta["merchant_part_generation_budget"] = map[string]any{"used": used + 1, "keys": keys}
	return true, nil
}
func TestPartRepairValidatesSourceBeforeSpendingAndReusesRequest(t *testing.T) {
	ctx := context.Background()
	m, base, repo := newGenerationManager(t, nil)
	a := &partAuthoring{generationAuthoring: base}
	m.authoring = a
	base.set["items"].(map[string]any)["zeta"] = map[string]any{"current_version_id": "v1", "state": "REVIEWABLE", "current_version": map[string]any{"parts": []any{map[string]any{"segment_index": 1, "display_text": "old part"}}}}
	req := MerchantPartRequest{ProductID: "zeta", VersionID: "v1", SegmentIndex: 2, IdempotencyKey: "click"}
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); !errors.Is(err, domain.ErrValidation) || a.calls != 0 {
		t.Fatalf("invalid part reached provider: %v", err)
	}
	if repo.session.Metadata["merchant_part_generation_budget"] != nil {
		t.Fatal("invalid part spent a quota")
	}
	req.SegmentIndex = 1
	for i := 0; i < 2; i++ {
		if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil {
			t.Fatal(err)
		}
	}
	rec := repo.session.Metadata["merchant_part_generation_budget"].(map[string]any)
	if rec["used"] != 1 {
		t.Fatal("repeated click spent another allowance")
	}
	item := base.set["items"].(map[string]any)["zeta"].(map[string]any)
	item["current_version_id"] = "v2" // repair committed but original response was lost
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil {
		t.Fatalf("known request must replay after commit: %v", err)
	}
	item["current_version_id"] = "v1"
	req.VersionID = "old-version"
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatal("stale source accepted")
	}
	rec["used"] = 10
	req.VersionID = "v1"
	req.IdempotencyKey = "new-click"
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); !errors.Is(err, domain.ErrMerchantPartGenerationLimit) || a.calls != 3 {
		t.Fatal("exhausted part budget reached provider")
	}
}
func TestManualPreparationStillWorksAfterAIQuotaExhausted(t *testing.T) {
	m, _, repo := newGenerationManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	repo.session.Metadata["merchant_generation_budget"] = map[string]any{"used": 3}
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
}
