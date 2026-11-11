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

func (r *memoryRuntimeControlRepo) BindMerchantPartWorkflow(_ context.Context, _, _, wf, key string) error {
	rec, _ := r.session.Metadata["merchant_part_generation_budget"].(map[string]any)
	ws, _ := rec["workflows"].(map[string]any)
	if ws == nil {
		ws = map[string]any{}
		rec["workflows"] = ws
	}
	ws[wf] = key
	return nil
}
func (r *memoryRuntimeControlRepo) RefundMerchantPartGeneration(_ context.Context, _, _, key string) (bool, error) {
	rec, _ := r.session.Metadata["merchant_part_generation_budget"].(map[string]any)
	keys, _ := rec["keys"].(map[string]bool)
	done, _ := rec["refunded"].(map[string]any)
	if !keys[key] || done[key] != nil {
		return false, nil
	}
	if done == nil {
		done = map[string]any{}
		rec["refunded"] = done
	}
	done[key] = true
	if used, _ := rec["used"].(int); used > 0 {
		rec["used"] = used - 1
	}
	failed, _ := rec["failed"].(int)
	rec["failed"] = failed + 1
	return true, nil
}

type failingPartAuthoring struct {
	*partAuthoring
	status string
	err    error
}

func (a *failingPartAuthoring) RegenerateMerchantPart(ctx context.Context, s, p string, i int, req map[string]any) (map[string]any, error) {
	if a.err != nil {
		return nil, a.err
	}
	return a.partAuthoring.RegenerateMerchantPart(ctx, s, p, i, req)
}
func (a *failingPartAuthoring) GetMerchantPartWorkflow(context.Context, string, string, string) (map[string]any, error) {
	return map[string]any{"status": a.status, "error_code": "part_content_rejected"}, nil
}

func newPartFixture(t *testing.T) (*merchantPreparationManager, *failingPartAuthoring, *memoryRuntimeControlRepo) {
	m, base, repo := newGenerationManager(t, nil)
	a := &failingPartAuthoring{partAuthoring: &partAuthoring{generationAuthoring: base}, status: "failed"}
	m.authoring = a
	base.set["items"].(map[string]any)["zeta"] = map[string]any{"current_version_id": "v1", "state": "REVIEWABLE", "current_version": map[string]any{"parts": []any{map[string]any{"segment_index": 1, "display_text": "old part"}}}}
	return m, a, repo
}

func TestFailedPartIsRefundedOnceAndNeverNegative(t *testing.T) {
	ctx := context.Background()
	m, a, repo := newPartFixture(t)
	req := MerchantPartRequest{ProductID: "zeta", VersionID: "v1", SegmentIndex: 1, IdempotencyKey: "click"}
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil {
		t.Fatal(err)
	}
	rec := repo.session.Metadata["merchant_part_generation_budget"].(map[string]any)
	if rec["used"] != 1 {
		t.Fatalf("reserve should hold one allowance, used=%v", rec["used"])
	}
	for i := 0; i < 3; i++ { // repeated polls refund only once
		out, err := m.GetPartWorkflow(ctx, "t1", "s1", "zeta", "part-job")
		if err != nil || out["quota_refunded"] != true || out["message"] != partNotChargedMessage {
			t.Fatalf("failed workflow not flagged as refunded: %v %v", out, err)
		}
	}
	if rec["used"] != 0 || rec["failed"] != 1 {
		t.Fatalf("want used=0 failed=1, got %v %v", rec["used"], rec["failed"])
	}
	// same click key replays (no new reserve, no second charge)
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil || rec["used"] != 0 || a.calls != 2 {
		t.Fatalf("replay changed budget: used=%v err=%v", rec["used"], err)
	}
}

func TestCompletedPartKeepsAllowance(t *testing.T) {
	ctx := context.Background()
	m, a, repo := newPartFixture(t)
	a.status = "completed"
	req := MerchantPartRequest{ProductID: "zeta", VersionID: "v1", SegmentIndex: 1, IdempotencyKey: "click"}
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err != nil {
		t.Fatal(err)
	}
	out, _ := m.GetPartWorkflow(ctx, "t1", "s1", "zeta", "part-job")
	if out["quota_refunded"] != nil || repo.session.Metadata["merchant_part_generation_budget"].(map[string]any)["used"] != 1 {
		t.Fatal("successful regeneration must stay charged")
	}
}

func TestRuntimeRejectRefundsAndFailureCeilingStopsSpam(t *testing.T) {
	ctx := context.Background()
	m, a, repo := newPartFixture(t)
	a.err = errors.New("runtime down")
	req := MerchantPartRequest{ProductID: "zeta", VersionID: "v1", SegmentIndex: 1, IdempotencyKey: "c0"}
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); err == nil {
		t.Fatal("want runtime error")
	}
	rec := repo.session.Metadata["merchant_part_generation_budget"].(map[string]any)
	if rec["used"] != 0 {
		t.Fatalf("rejected dispatch still charged: %v", rec["used"])
	}
	a.err = nil
	rec["failed"] = maxPartFailures
	req.IdempotencyKey = "c-next"
	before := a.calls
	if _, err := m.RegeneratePart(ctx, "t1", "s1", req); !errors.Is(err, domain.ErrMerchantPartFailureLimit) || a.calls != before {
		t.Fatalf("failure ceiling not enforced: %v", err)
	}
}
