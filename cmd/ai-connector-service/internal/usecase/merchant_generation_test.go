package usecase

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type generationAuthoring struct {
	merchantAuthoringStub
	created   map[string]any
	set       map[string]any
	starts    []map[string]any
	cancels   int
	batchStat string
	getErr    error
}

func (a *generationAuthoring) CreateMerchantScriptSet(_ context.Context, req map[string]any) (map[string]any, error) {
	a.created = req
	return map[string]any{"id": "set-1", "merchant_scope": map[string]any{"tenant_id": "t1", "business_session_id": "s1"}}, nil
}

func (a *generationAuthoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return a.set, nil
}

func (a *generationAuthoring) StartMerchantGeneration(_ context.Context, _ string, req map[string]any) (map[string]any, error) {
	a.starts = append(a.starts, req)
	a.batchStat = "running"
	return map[string]any{"batch_id": fmt.Sprintf("batch-%d", len(a.starts)), "status": "queued"}, nil
}

func (a *generationAuthoring) GetMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	if a.getErr != nil {
		return nil, a.getErr
	}
	return map[string]any{"outcome": a.batchStat, "products": []any{
		map[string]any{"product_id": "zeta", "status": "done"},
		map[string]any{"product_id": "alpha", "status": "failed", "error": "raw english"},
		map[string]any{"product_id": "mid", "status": "running"},
	}}, nil
}

func (a *generationAuthoring) CancelMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	a.cancels++
	a.batchStat = "cancelled"
	return map[string]any{"status": "cancelling"}, nil
}

func newGenerationManager(t *testing.T, products []domain.AIProductContext) (*merchantPreparationManager, *generationAuthoring, *memoryRuntimeControlRepo) {
	t.Helper()
	auth := &generationAuthoring{set: map[string]any{
		"id":             "set-1",
		"product_ids":    []any{"zeta", "alpha", "mid"},
		"merchant_scope": map[string]any{"tenant_id": "t1", "business_session_id": "s1"},
		"items": map[string]any{
			"zeta": map[string]any{"current_version_id": "v1"},
		},
	}}
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{Metadata: map[string]any{
		"merchant_preparation": map[string]any{"script_set_id": "set-1"},
	}}}
	manager := NewMerchantPreparationManager(&fakeAIContextRepository{products: products}, &runtimeCatalogControlStub{}, repo, auth, MerchantPreparationOptions{})
	return manager.(*merchantPreparationManager), auth, repo
}

func TestMerchantCreateKeepsOwnerOrder(t *testing.T) {
	m, auth, _ := newGenerationManager(t, []domain.AIProductContext{
		{ID: "zeta", Name: "Z"}, {ID: "alpha", Name: "A"}, {ID: "mid", Name: "M"},
	})
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if auth.created["transition_policy"] != "ORDER_AWARE" {
		t.Fatalf("transition_policy = %v", auth.created["transition_policy"])
	}
	if got := auth.created["product_ids"]; !reflect.DeepEqual(got, []string{"zeta", "alpha", "mid"}) {
		t.Fatalf("product_ids = %v, want owner order", got)
	}
}

func TestMerchantGenerationLifecycle(t *testing.T) {
	ctx := context.Background()
	m, auth, _ := newGenerationManager(t, nil)

	idle, err := m.GetGeneration(ctx, "t1", "s1")
	if err != nil || idle["status"] != "idle" || idle["total"] != 3 || idle["done"] != 0 {
		t.Fatalf("idle = %v, %v", idle, err)
	}

	started, err := m.StartGeneration(ctx, "t1", "s1")
	if err != nil || started["status"] != "running" || started["total"] != 3 || started["done"] != 0 || len(started["products"].([]map[string]any)) != 3 || started["batch_id"] != "batch-1" {
		t.Fatalf("start = %v, %v", started, err)
	}
	req := auth.starts[0]
	if !reflect.DeepEqual(req["product_ids"], []string{"zeta", "alpha", "mid"}) || req["target_duration_s"] != 180 || req["ordered_units"] != true {
		t.Fatalf("runtime request = %v", req)
	}

	again, err := m.StartGeneration(ctx, "t1", "s1")
	if err != nil || again["batch_id"] != "batch-1" || len(auth.starts) != 1 {
		t.Fatalf("second start must reuse running batch: %v %v starts=%d", again, err, len(auth.starts))
	}

	if _, err := m.CancelGeneration(ctx, "t1", "s1"); err != nil || auth.cancels != 1 {
		t.Fatalf("cancel err=%v cancels=%d", err, auth.cancels)
	}

	auth.batchStat = "partial"
	view, _ := m.GetGeneration(ctx, "t1", "s1")
	prods := view["products"].([]map[string]any)
	if view["status"] != "partial" || prods[0]["state"] != "done" || prods[1]["state"] != "failed" || prods[2]["state"] != "running" || strings.Contains(fmt.Sprint(prods[1]["message"]), "raw") || prods[1]["product_id"] != "alpha" {
		t.Fatalf("partial view = %v", view)
	}

	auth.batchStat = "succeeded"
	if _, err := m.StartGeneration(ctx, "t1", "s1"); err != nil || len(auth.starts) != 2 {
		t.Fatalf("restart after finish: err=%v starts=%d", err, len(auth.starts))
	}
	if auth.starts[0]["idempotency_key"] == auth.starts[1]["idempotency_key"] {
		t.Fatal("restart reused the old idempotency key")
	}
}

func TestMerchantGenerationIgnoresRecordOfOtherSet(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session.Metadata[merchantGenerationKey] = map[string]any{"script_set_id": "old-set", "batch_id": "b"}
	view, err := m.GetGeneration(context.Background(), "t1", "s1")
	if err != nil || view["status"] != "idle" {
		t.Fatalf("view = %v, %v", view, err)
	}
	if _, err := m.CancelGeneration(context.Background(), "t1", "s1"); err == nil {
		t.Fatal("cancel without own batch must fail")
	}
}

func TestMerchantGenerationPriorBatchGoneStartsFresh(t *testing.T) {
	ctx := context.Background()
	m, auth, repo := newGenerationManager(t, nil)
	repo.session.Metadata[merchantGenerationKey] = map[string]any{"script_set_id": "set-1", "batch_id": "gone"}
	auth.getErr = &AIRuntimeHTTPError{StatusCode: 404}
	view, err := m.GetGeneration(ctx, "t1", "s1")
	if err != nil || view["status"] != "idle" {
		t.Fatalf("get with 404 prior batch = %v, %v", view, err)
	}
	if _, err := m.StartGeneration(ctx, "t1", "s1"); err != nil || len(auth.starts) != 1 {
		t.Fatalf("start with 404 prior batch: err=%v starts=%d", err, len(auth.starts))
	}
	auth.getErr = &AIRuntimeHTTPError{StatusCode: 500}
	if _, err := m.GetGeneration(ctx, "t1", "s1"); err == nil {
		t.Fatal("non-404 error must surface")
	}
}

func TestMerchantGenerationRefusesApprovedOrBoundSet(t *testing.T) {
	ctx := context.Background()
	m, auth, repo := newGenerationManager(t, nil)
	auth.set["items"].(map[string]any)["alpha"] = map[string]any{"state": "APPROVED"}
	if _, err := m.StartGeneration(ctx, "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || len(auth.starts) != 0 {
		t.Fatalf("approved set: err=%v starts=%d", err, len(auth.starts))
	}
	delete(auth.set["items"].(map[string]any), "alpha")
	repo.session.Metadata[executioncontract.MerchantBindingKey] = map[string]any{"script_set_id": "set-1"}
	if _, err := m.StartGeneration(ctx, "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("bound set: err=%v", err)
	}
}

func TestMerchantGenerationRejectsMissingSetID(t *testing.T) {
	m, auth, _ := newGenerationManager(t, nil)
	delete(auth.set, "id")
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v", err)
	}
}

func TestGenerationViewCancelledProductIsPendingNotWaiting(t *testing.T) {
	set := map[string]any{"product_ids": []any{"a"}}
	view := generationView(set, map[string]any{"products": []any{map[string]any{"product_id": "a", "status": "cancelled"}}}, "idle")
	p := view["products"].([]map[string]any)[0]
	if p["state"] != "pending" || p["message"] == "Đang chờ" {
		t.Fatalf("cancelled product = %v", p)
	}
}
