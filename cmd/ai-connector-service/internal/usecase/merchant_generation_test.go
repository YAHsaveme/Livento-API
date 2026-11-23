package usecase

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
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
	startErr  error
	mu        sync.Mutex
}

func (a *generationAuthoring) CreateMerchantScriptSet(_ context.Context, req map[string]any) (map[string]any, error) {
	a.created = req
	return map[string]any{"id": "set-1", "merchant_scope": map[string]any{"tenant_id": "t1", "business_session_id": "s1"}}, nil
}

func (a *generationAuthoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return a.set, nil
}

func (a *generationAuthoring) StartMerchantGeneration(_ context.Context, setID string, req map[string]any) (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if setID != "set-1" {
		return nil, &AIRuntimeHTTPError{StatusCode: 404}
	}
	a.starts = append(a.starts, req)
	a.batchStat = "running"
	if a.startErr != nil {
		return nil, a.startErr
	}
	return map[string]any{"batch_id": fmt.Sprintf("batch-%d", len(a.starts)), "status": "queued"}, nil
}

func TestGenerationRetryPinsReservedTargetAcrossPolicyChange(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	auth.startErr = errors.New("lost response")
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err == nil {
		t.Fatal("expected lost response")
	}
	m.opts.GenerationTargetSeconds = 420
	auth.set["items"].(map[string]any)["zeta"] = map[string]any{"current_version": map[string]any{"display_text": "Đã soạn"}}
	auth.startErr = nil
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if len(auth.starts) != 2 || auth.starts[1]["target_duration_s"] != 360 || !reflect.DeepEqual(auth.starts[0], auth.starts[1]) {
		t.Fatal("ambiguous retry changed request payload")
	}
	if generationBudgetUsed(repo.script) != 1 {
		t.Fatal("retry spent twice")
	}
	view, err := m.GetGeneration(context.Background(), "t1", "s1")
	if err != nil || view["target_duration_s"] != 360 {
		t.Fatal("running view lost pinned target")
	}
}

func (a *generationAuthoring) GetMerchantGeneration(_ context.Context, setID, batchID string) (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.getErr != nil {
		return nil, a.getErr
	}
	if setID != "set-1" || !strings.HasPrefix(batchID, "batch-") || batchID > fmt.Sprintf("batch-%d", len(a.starts)) {
		return nil, &AIRuntimeHTTPError{StatusCode: 404}
	}
	return map[string]any{"outcome": a.batchStat, "products": []any{
		map[string]any{"product_id": "zeta", "status": "done"},
		map[string]any{"product_id": "alpha", "status": "failed", "error": "raw english"},
		map[string]any{"product_id": "mid", "status": "running"},
	}}, nil
}

func (a *generationAuthoring) CancelMerchantGeneration(_ context.Context, setID, batchID string) (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if setID != "set-1" || batchID == "" {
		return nil, &AIRuntimeHTTPError{StatusCode: 404}
	}
	a.cancels++
	a.batchStat = "cancelled"
	return map[string]any{"status": "cancelling"}, nil
}

func newGenerationManager(t *testing.T, products []domain.AIProductContext) (*merchantPreparationManager, *generationAuthoring, *memoryRuntimeControlRepo) {
	t.Helper()
	if products == nil {
		products = []domain.AIProductContext{{ID: "zeta", Name: "Z"}, {ID: "alpha", Name: "A"}, {ID: "mid", Name: "M"}}
	}
	auth := &generationAuthoring{set: map[string]any{
		"id":             "set-1",
		"product_ids":    []any{"zeta", "alpha", "mid"},
		"merchant_scope": map[string]any{"tenant_id": "t1", "business_session_id": "s1"},
		"items": map[string]any{
			"zeta": map[string]any{"current_version_id": "v1", "current_version": map[string]any{}},
		},
	}}
	repo := &memoryRuntimeControlRepo{
		session: &domain.AIRuntimeSession{Metadata: map[string]any{}},
		script:  map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-1"}},
	}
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
	if !reflect.DeepEqual(req["product_ids"], []string{"zeta", "alpha", "mid"}) || req["target_duration_s"] != 360 || req["ordered_units"] != true {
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

func (r *memoryRuntimeControlRepo) ReserveMerchantGeneration(_ context.Context, _, _, setID, prev, key string, limit, targetSeconds int, productIDs []string, replaceExisting bool) (bool, error) {
	meta := r.script
	prep, _ := meta["merchant_preparation"].(map[string]any)
	if prep["script_set_id"] != setID || storedBatchID(meta, setID) != prev {
		return false, nil
	}
	rec, _ := meta["merchant_generation_budget"].(map[string]any)
	used, _ := rec["used"].(int)
	if rec["request_key"] == key {
		return true, nil
	}
	if used >= limit {
		return false, nil
	}
	meta["merchant_generation_budget"] = map[string]any{
		"request_key": key, "used": used + 1, "target_seconds": targetSeconds,
		"product_ids": productIDs, "replace_existing": replaceExisting,
	}
	return true, nil
}

func TestGenerationBudgetSurvivesSetReplacementAndBlocksBeforeProvider(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	for i := 0; i < 3; i++ {
		if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
			t.Fatal(err)
		}
		auth.batchStat = "succeeded"
	}
	delete(repo.script, merchantGenerationKey) // a fresh preparation cannot reset the budget
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrMerchantGenerationLimit) {
		t.Fatalf("err=%v", err)
	}
	if len(auth.starts) != 3 {
		t.Fatalf("paid calls=%d", len(auth.starts))
	}
}

func TestMerchantGenerationIgnoresRecordOfOtherSet(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.script[merchantGenerationKey] = map[string]any{"script_set_id": "old-set", "batch_id": "b"}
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
	repo.script[merchantGenerationKey] = map[string]any{"script_set_id": "set-1", "batch_id": "gone"}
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
	view := generationView(set, map[string]any{"products": []any{map[string]any{"product_id": "a", "status": "cancelled"}}}, "idle", nil)
	p := view["products"].([]map[string]any)[0]
	if p["state"] != "pending" || p["message"] == "Đang chờ" {
		t.Fatalf("cancelled product = %v", p)
	}
}

func TestMerchantGenerationConcurrentStartsCreateOneBatch(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	var wg sync.WaitGroup
	ids := make([]any, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			view, err := m.StartGeneration(context.Background(), "t1", "s1")
			if err == nil {
				ids[i] = view["batch_id"]
			}
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != "batch-1" {
			t.Fatalf("batch ids = %v, want all batch-1", ids)
		}
	}
	if len(auth.starts) != 1 {
		t.Fatalf("runtime starts = %d, want 1", len(auth.starts))
	}
	if rec := repo.script[merchantGenerationKey].(map[string]any); rec["batch_id"] != "batch-1" {
		t.Fatalf("record = %v", rec)
	}
}

type failingMetaRepo struct {
	*memoryRuntimeControlRepo
	calls, failAt int
}

func (r *failingMetaRepo) GetRuntimeSession(ctx context.Context, t, s string) (*domain.AIRuntimeSession, error) {
	r.calls++
	if r.calls == r.failAt {
		return nil, errors.New("db down")
	}
	return r.memoryRuntimeControlRepo.GetRuntimeSession(ctx, t, s)
}

func TestMerchantGenerationMetadataReadErrorsPropagate(t *testing.T) {
	for _, failAt := range []int{1} { // 1 = initial metadata read (only scriptMeta reads the runtime row now)
		m, auth, repo := newGenerationManager(t, nil)
		m.sessions = &failingMetaRepo{memoryRuntimeControlRepo: repo, failAt: failAt}
		if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err == nil {
			t.Fatalf("failAt=%d: read error was swallowed", failAt)
		}
		if failAt == 1 && len(auth.starts) != 0 {
			t.Fatal("start must not reach Runtime when the metadata read failed")
		}
	}
	m, _, repo := newGenerationManager(t, nil)
	m.sessions = &failingMetaRepo{memoryRuntimeControlRepo: repo, failAt: 1}
	if _, err := m.GetGeneration(context.Background(), "t1", "s1"); err == nil {
		t.Fatal("get swallowed a metadata read error")
	}
}

func TestGenerationViewDoneCountsFailedToo(t *testing.T) {
	set := map[string]any{"product_ids": []any{"a", "b", "c"}}
	view := generationView(set, map[string]any{"products": []any{
		map[string]any{"product_id": "a", "status": "done"},
		map[string]any{"product_id": "b", "status": "failed"},
		map[string]any{"product_id": "c", "status": "running"},
	}}, "running", nil)
	if view["done"] != 2 {
		t.Fatalf("done = %v, want 2", view["done"])
	}
}

// MergeMerchantGenerationIf mirrors the Postgres compare-and-set for the in-memory fake.
func (r *memoryRuntimeControlRepo) MergeMerchantGenerationIf(_ context.Context, _, _, setID, prev, batchID string) (bool, error) {
	meta := r.script
	prep, _ := meta["merchant_preparation"].(map[string]any)
	if s, _ := prep["script_set_id"].(string); s != setID {
		return false, nil
	}
	if storedBatchID(meta, setID) != prev {
		return false, nil
	}
	budget, _ := meta["merchant_generation_budget"].(map[string]any)
	meta[merchantGenerationKey] = map[string]any{"script_set_id": setID, "batch_id": batchID, "product_ids": budget["product_ids"]}
	return true, nil
}

func TestMerchantGenerationStartRefusesWhenPreparationReplaced(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	// Preparation switches to another set after Start resolved set-1 (simulated by
	// the fake Runtime start swapping the stored preparation mid-flight).
	m.authoring = &swapOnStart{generationAuthoring: auth, repo: repo}
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("err = %v, want invalid transition", err)
	}
	if _, ok := repo.script[merchantGenerationKey]; ok {
		t.Fatal("record must not be written for a replaced preparation")
	}
}

type swapOnStart struct {
	*generationAuthoring
	repo *memoryRuntimeControlRepo
}

func (s *swapOnStart) StartMerchantGeneration(ctx context.Context, setID string, req map[string]any) (map[string]any, error) {
	out, err := s.generationAuthoring.StartMerchantGeneration(ctx, setID, req)
	s.repo.script["merchant_preparation"] = map[string]any{"script_set_id": "set-2"}
	return out, err
}

func TestMerchantGenerationLockMapDoesNotGrow(t *testing.T) {
	m, _, _ := newGenerationManager(t, nil)
	for i := 0; i < 5; i++ {
		m.lockGeneration("t", fmt.Sprint("s", i))()
	}
	_, _ = m.StartGeneration(context.Background(), "t1", "s1")
	m.genMu.Lock()
	defer m.genMu.Unlock()
	if len(m.genLocks) != 0 {
		t.Fatalf("lock map has %d leftover entries", len(m.genLocks))
	}
}

func TestSaveDraftsOmitsEmptySpokenTextAndNilRevision(t *testing.T) {
	m, auth, _ := newGenerationManager(t, nil)
	rec := &draftRecorder{generationAuthoring: auth}
	m.authoring = rec
	rev := 3
	_, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{
		{ProductID: "zeta", DisplayText: "A"},
		{ProductID: "alpha", DisplayText: "B", SpokenText: "b nói", Revision: &rev},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rec.bodies[0], map[string]any{"display_text": "A"}) {
		t.Fatalf("body 0 = %v", rec.bodies[0])
	}
	if !reflect.DeepEqual(rec.bodies[1], map[string]any{"display_text": "B", "spoken_text": "b nói", "revision": 3}) {
		t.Fatalf("body 1 = %v", rec.bodies[1])
	}
}

type draftRecorder struct {
	*generationAuthoring
	bodies []map[string]any
}

func (d *draftRecorder) SaveMerchantDraft(_ context.Context, _, _ string, body map[string]any) (map[string]any, error) {
	d.bodies = append(d.bodies, body)
	return map[string]any{}, nil
}

func TestMerchantCreateWithoutSellableProductsIsNoSellableProducts(t *testing.T) {
	m, auth, _ := newGenerationManager(t, []domain.AIProductContext{})
	_, err := m.Create(context.Background(), "t1", "s1")
	if !errors.Is(err, domain.ErrNoSellableProducts) || !errors.Is(err, domain.ErrValidation) || auth.created != nil {
		t.Fatalf("err = %v, created = %v", err, auth.created)
	}
}

func TestGenerationWithoutSellableProductsDoesNotSpendBudget(t *testing.T) {
	for _, source := range []string{"catalog", "script set"} {
		t.Run(source, func(t *testing.T) {
			m, auth, repo := newGenerationManager(t, nil)
			switch source {
			case "catalog":
				m.contextRepo = &fakeAIContextRepository{}
			case "script set":
				auth.set["product_ids"] = []any{}
			}
			_, err := m.StartGeneration(context.Background(), "t1", "s1")
			if !errors.Is(err, domain.ErrNoSellableProducts) || len(auth.starts) != 0 || generationBudgetUsed(repo.script) != 0 {
				t.Fatalf("err = %v, starts = %d, budget = %d", err, len(auth.starts), generationBudgetUsed(repo.script))
			}
		})
	}
}

func TestGenerationWritesOnlyEmptyProductsWhenOthersHaveText(t *testing.T) {
	m, auth, _ := newGenerationManager(t, nil)
	auth.set["items"] = map[string]any{
		"zeta":  map[string]any{"current_version_id": "v1", "state": "REVIEWABLE", "current_version": map[string]any{"display_text": "Lời đã soạn"}},
		"alpha": map[string]any{"current_version_id": nil, "state": "EMPTY", "current_version": nil},
		"mid":   map[string]any{"state": "Empty"},
	}
	view, err := m.StartGeneration(context.Background(), "t1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	req := auth.starts[0]
	if !reflect.DeepEqual(req["product_ids"], []string{"alpha", "mid"}) || req["replace_existing"] != false {
		t.Fatalf("runtime request = %v", req)
	}
	if view["done"] != 1 || view["total"] != 3 || view["products"].([]map[string]any)[0]["state"] != "done" {
		t.Fatalf("generation progress = %v", view)
	}
}

func TestGenerationRewritesEverythingWhenBlankProductIsNotFillable(t *testing.T) {
	written := map[string]any{"state": "REVIEWABLE", "current_version": map[string]any{"spoken_text": "Lời đã soạn"}}
	empty := map[string]any{"state": "EMPTY"}
	for name, blank := range map[string]map[string]any{
		"original mid fixture": {"current_version_id": "v2", "current_version": map[string]any{"display_text": " ", "parts": []any{}}},
		"blank version":        {"state": "EMPTY", "current_version_id": "v2", "current_version": map[string]any{"display_text": " ", "parts": []any{}}},
		"version without body": {"state": "EMPTY", "current_version_id": "v2"},
		"version without ID":   {"state": "EMPTY", "current_version": map[string]any{}},
		"failed":               {"state": "FAILED"},
		"cancelled":            {"state": "CANCELLED"},
		"gate failed":          {"state": "GATE_FAILED"},
		"draft":                {"state": "DRAFT"},
		"missing state":        {},
	} {
		t.Run(name, func(t *testing.T) {
			m, auth, _ := newGenerationManager(t, nil)
			auth.set["items"] = map[string]any{"zeta": written, "alpha": empty, "mid": blank}
			if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
				t.Fatal(err)
			}
			if len(auth.starts) != 1 {
				t.Fatalf("runtime starts = %v, want one request", auth.starts)
			}
			req := auth.starts[0]
			if !reflect.DeepEqual(req["product_ids"], []string{"zeta", "alpha", "mid"}) || req["replace_existing"] != true {
				t.Fatalf("runtime request = %v", req)
			}
		})
	}
}

func TestGenerationRewritesEverythingWhenAllOrNoneHaveText(t *testing.T) {
	written := map[string]any{"current_version": map[string]any{"parts": []any{map[string]any{"display_text": "Phần một"}}}}
	for name, items := range map[string]map[string]any{
		"none": {"zeta": map[string]any{"state": "EMPTY"}, "alpha": map[string]any{"state": "EMPTY"}, "mid": map[string]any{"state": "EMPTY"}},
		"all":  {"zeta": written, "alpha": written, "mid": written},
	} {
		m, auth, _ := newGenerationManager(t, nil)
		auth.set["items"] = items
		if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
			t.Fatal(err)
		}
		req := auth.starts[0]
		if !reflect.DeepEqual(req["product_ids"], []string{"zeta", "alpha", "mid"}) || req["replace_existing"] != true {
			t.Fatalf("%s: runtime request = %v", name, req)
		}
	}
}
