package usecase

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// ---- requireAuthorable: the stream status gate on the calls that spend LLM budget ----

func TestRequireAuthorableAllowsTheStatesAScriptIsComposedIn(t *testing.T) {
	for _, status := range []string{"draft", "scheduled", "preparing", "ready", "live", "paused"} {
		t.Run(status, func(t *testing.T) {
			m, _, repo := newGenerationManager(t, nil)
			repo.streamStatus = status
			if err := m.requireAuthorable(context.Background(), "t1", "s1"); err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestRequireAuthorableRefusesEndedStates(t *testing.T) {
	for _, status := range []string{"ending", "ended", "canceled", "failed", "unknown"} {
		t.Run(status, func(t *testing.T) {
			m, _, repo := newGenerationManager(t, nil)
			repo.streamStatus = status
			if err := m.requireAuthorable(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestRequireAuthorableOfAnUnknownStreamIsNotFound(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.streamStatusErr = domain.ErrAIRuntimeSessionNotFound
	if err := m.requireAuthorable(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestRequireAuthorableFailsClosedWhenTheStatusCannotBeRead(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	m.sessions = struct {
		domain.AIRuntimeSessionRepository
	}{repo}
	if err := m.requireAuthorable(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateRefusesAnEndedStreamBeforeTheRuntimeIsCalled(t *testing.T) {
	m, auth, repo := newGenerationManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	repo.streamStatus = "ended"
	_, err := m.Create(context.Background(), "t1", "s1")
	if !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || auth.created != nil {
		t.Fatalf("err = %v, runtime create called = %v", err, auth.created != nil)
	}
}

func TestStartGenerationRefusesAnEndedStreamBeforeAnyPaidCall(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	repo.streamStatus = "canceled"
	_, err := m.StartGeneration(context.Background(), "t1", "s1")
	if !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || len(auth.starts) != 0 {
		t.Fatalf("err = %v, paid calls = %d", err, len(auth.starts))
	}
}

func TestStartGenerationRefusalDoesNotSpendTheBudget(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.streamStatus = "failed"
	_, _ = m.StartGeneration(context.Background(), "t1", "s1")
	if generationBudgetUsed(repo.script) != 0 {
		t.Fatalf("budget spent on a refused stream: %#v", repo.script)
	}
}

func TestRegeneratePartRefusesAnEndedStream(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.streamStatus = "ended"
	_, err := m.RegeneratePart(context.Background(), "t1", "s1", MerchantPartRequest{ProductID: "zeta", VersionID: "v1", IdempotencyKey: "k"})
	if !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("err = %v", err)
	}
}

// draftAuthoring records the writes that must stay possible whatever the stream status.
type draftAuthoring struct {
	*generationAuthoring
	saved, submitted, approved []string
}

func (a *draftAuthoring) SaveMerchantDraft(_ context.Context, _, productID string, _ map[string]any) (map[string]any, error) {
	a.saved = append(a.saved, productID)
	return nil, nil
}

func (a *draftAuthoring) SubmitMerchantDraft(_ context.Context, _, productID string) (map[string]any, error) {
	a.submitted = append(a.submitted, productID)
	return nil, nil
}

func (a *draftAuthoring) ApproveMerchantScriptSet(_ context.Context, _, _ string, body map[string]any) (map[string]any, error) {
	a.approved = append(a.approved, fmt.Sprint(body["product_ids"]))
	return nil, nil
}

func newDraftManager(t *testing.T, status string) (*merchantPreparationManager, *draftAuthoring) {
	t.Helper()
	m, auth, repo := newGenerationManager(t, nil)
	repo.session, repo.streamStatus = nil, status
	draft := &draftAuthoring{generationAuthoring: auth}
	m.authoring = draft
	return m, draft
}

func TestSaveDraftsWorksWithoutARuntimeRowWhateverTheStreamStatus(t *testing.T) {
	m, draft := newDraftManager(t, "ended")
	_, err := m.SaveDrafts(context.Background(), "t1", "s1", []MerchantDraft{{ProductID: "zeta", DisplayText: "xin chào"}})
	if err != nil || len(draft.saved) != 1 {
		t.Fatalf("err = %v, saved = %v", err, draft.saved)
	}
}

func TestSubmitWorksWithoutARuntimeRowWhateverTheStreamStatus(t *testing.T) {
	m, draft := newDraftManager(t, "ended")
	if _, err := m.Submit(context.Background(), "t1", "s1", []string{"zeta"}); err != nil || len(draft.submitted) != 1 {
		t.Fatalf("err = %v, submitted = %v", err, draft.submitted)
	}
}

func TestApproveWorksWithoutARuntimeRowWhateverTheStreamStatus(t *testing.T) {
	m, draft := newDraftManager(t, "ended")
	if _, err := m.Approve(context.Background(), "t1", "s1", "owner-1", []string{"zeta"}, map[string]string{"zeta": "v1"}); err != nil || len(draft.approved) != 1 {
		t.Fatalf("err = %v, approved = %v", err, draft.approved)
	}
}

// ---- authoring before any runtime row exists ----

func TestStartGenerationWithoutARuntimeRowStartsABatch(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	repo.session = nil
	view, err := m.StartGeneration(context.Background(), "t1", "s1")
	if err != nil || view["status"] != "running" || len(auth.starts) != 1 {
		t.Fatalf("view = %v, err = %v, starts = %d", view, err, len(auth.starts))
	}
}

func TestStartGenerationWithoutARuntimeRowSpendsTheBudgetInTheStore(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if generationBudgetUsed(repo.script) != 1 {
		t.Fatalf("store = %#v", repo.script)
	}
}

func TestGetGenerationWithoutARuntimeRowReportsIdle(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	view, err := m.GetGeneration(context.Background(), "t1", "s1")
	if err != nil || view["status"] != "idle" {
		t.Fatalf("view = %v, err = %v", view, err)
	}
}

func TestCancelGenerationWithoutARuntimeRowCancelsTheBatch(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	repo.session = nil
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CancelGeneration(context.Background(), "t1", "s1"); err != nil || auth.cancels != 1 {
		t.Fatalf("err = %v, cancels = %d", err, auth.cancels)
	}
}

func TestAuthoringPolicyWithoutARuntimeRowIsReadable(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	view, err := m.GetAuthoringPolicy(context.Background(), "t1", "s1")
	if err != nil || view["remaining_generations"] != 3 {
		t.Fatalf("view = %v, err = %v", view, err)
	}
}

func TestMerchantBindingIsEmptyWithoutARuntimeRow(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	if _, bound := meta[executioncontract.MerchantBindingKey]; err != nil || bound {
		t.Fatalf("meta = %#v, err = %v", meta, err)
	}
}

func TestMerchantBindingIsStillReadFromTheRuntimeRowWhenThereIsOne(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session.Metadata = map[string]any{executioncontract.MerchantBindingKey: map[string]any{"script_set_id": "set-1"}}
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	if _, bound := meta[executioncontract.MerchantBindingKey]; err != nil || !bound {
		t.Fatalf("meta = %#v, err = %v", meta, err)
	}
}

func TestStartGenerationStillRefusesABoundSetOnceTheAvatarRowExists(t *testing.T) {
	m, auth, repo := newGenerationManager(t, nil)
	repo.session.Metadata[executioncontract.MerchantBindingKey] = map[string]any{"script_set_id": "set-1"}
	_, err := m.StartGeneration(context.Background(), "t1", "s1")
	if !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || len(auth.starts) != 0 {
		t.Fatalf("err = %v, starts = %d", err, len(auth.starts))
	}
}

// ---- product facts fingerprint ----

func fingerprintProducts() []domain.AIProductContext {
	quantity := 5
	return []domain.AIProductContext{
		{
			ID: "zeta", Name: "Z",
			CurrentPrice:     &domain.AIPriceContext{Amount: "199000", Currency: "VND"},
			Claims:           []domain.AIProductClaimContext{{ClaimType: "feature", Text: "Vải cotton"}},
			CurrentInventory: &domain.AIInventoryContext{Source: "shop", AvailableQuantity: &quantity},
		},
		{ID: "alpha", Name: "A"},
	}
}

// createdManager has created its script set from fingerprintProducts, so the store holds the fingerprint.
func createdManager(t *testing.T) (*merchantPreparationManager, *fakeAIContextRepository, *memoryRuntimeControlRepo) {
	t.Helper()
	m, _, repo := newGenerationManager(t, fingerprintProducts())
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	return m, m.contextRepo.(*fakeAIContextRepository), repo
}

func TestCreateStoresTheFactsFingerprintNextToThePointer(t *testing.T) {
	_, _, repo := createdManager(t)
	fingerprint, _ := repo.script[merchantFactsFingerprintKey].(map[string]any)
	if fingerprint["stable"] == "" || fingerprint["stable"] == nil || fingerprint["facts_version"] == nil {
		t.Fatalf("store = %#v", repo.script)
	}
}

func TestFactsDriftOfAnUnchangedCatalogIsNone(t *testing.T) {
	m, _, repo := createdManager(t)
	drift, err := m.factsDrift(context.Background(), "t1", "s1", repo.script)
	if err != nil || drift != factsUnchanged {
		t.Fatalf("drift = %v, err = %v", drift, err)
	}
}

func TestFactsDriftBlocksOnAChangeThatMakesTheApprovedTextWrong(t *testing.T) {
	changes := map[string]func([]domain.AIProductContext) []domain.AIProductContext{
		"price changed": func(p []domain.AIProductContext) []domain.AIProductContext {
			p[0].CurrentPrice = &domain.AIPriceContext{Amount: "149000", Currency: "VND"}
			return p
		},
		"claim changed": func(p []domain.AIProductContext) []domain.AIProductContext {
			p[0].Claims = []domain.AIProductClaimContext{{ClaimType: "feature", Text: "Vải lanh"}}
			return p
		},
		"claim added": func(p []domain.AIProductContext) []domain.AIProductContext {
			p[0].Claims = append(p[0].Claims, domain.AIProductClaimContext{ClaimType: "benefit", Text: "Mát"})
			return p
		},
		"discount added": func(p []domain.AIProductContext) []domain.AIProductContext {
			until := time.Now().Add(time.Hour)
			p[0].LivePromotion = &domain.AILivePromotionContext{PromotionText: "Giảm 20%", PromotionValidUntil: &until}
			return p
		},
		"products reordered": func(p []domain.AIProductContext) []domain.AIProductContext {
			p[0], p[1] = p[1], p[0]
			return p
		},
		"product removed": func(p []domain.AIProductContext) []domain.AIProductContext { return p[:1] },
		"product added": func(p []domain.AIProductContext) []domain.AIProductContext {
			return append(p, domain.AIProductContext{ID: "mid", Name: "M"})
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			m, products, repo := createdManager(t)
			products.products = change(products.products)
			drift, err := m.factsDrift(context.Background(), "t1", "s1", repo.script)
			if err != nil || drift != factsBlockingChange {
				t.Fatalf("drift = %v, err = %v", drift, err)
			}
		})
	}
}

func TestFactsDriftOnlyWarnsForChangesThatDoNotMakeTheTextWrong(t *testing.T) {
	changes := map[string]func([]domain.AIProductContext){
		"stock changed": func(p []domain.AIProductContext) {
			quantity := 1
			p[0].CurrentInventory = &domain.AIInventoryContext{Source: "shop", AvailableQuantity: &quantity}
		},
		"stock captured again": func(p []domain.AIProductContext) {
			at := time.Now()
			p[0].CurrentInventory.CapturedAt = &at
		},
		"brand changed": func(p []domain.AIProductContext) { p[0].Brand = "Livento" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			m, products, repo := createdManager(t)
			change(products.products)
			drift, err := m.factsDrift(context.Background(), "t1", "s1", repo.script)
			if err != nil || drift != factsMinorChange {
				t.Fatalf("drift = %v, err = %v", drift, err)
			}
		})
	}
}

func TestFactsDriftIgnoresASessionCreatedBeforeTheFingerprintExisted(t *testing.T) {
	m, products, repo := createdManager(t)
	delete(repo.script, merchantFactsFingerprintKey)
	products.products[0].CurrentPrice = &domain.AIPriceContext{Amount: "1", Currency: "VND"}
	drift, err := m.factsDrift(context.Background(), "t1", "s1", repo.script)
	if err != nil || drift != factsUnchanged {
		t.Fatalf("drift = %v, err = %v", drift, err)
	}
}

func TestOrderCodeChangesDoNotMoveTheFingerprint(t *testing.T) {
	m, _, repo := createdManager(t)
	m.opts.OrderCodes = fixedOrderCodes{code: "A1"}
	drift, err := m.factsDrift(context.Background(), "t1", "s1", repo.script)
	if err != nil || drift != factsUnchanged {
		t.Fatalf("drift = %v, err = %v", drift, err)
	}
}

type fixedOrderCodes struct{ code string }

func (f fixedOrderCodes) GetOrderSettings(context.Context, string, string, time.Time) (domain.OrderSettingsView, error) {
	return domain.OrderSettingsView{Enabled: true, Codes: []domain.OrderSettingsCode{{ProductID: "zeta", Code: f.code, Accepting: true}}}, nil
}

// bindControlStub only answers the bind call, so a Bind that reaches it was not refused earlier.
type bindControlStub struct {
	domain.AIRuntimeControlUsecase
	binds int
}

func (s *bindControlStub) BindScriptSet(_ context.Context, _, _ string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	s.binds++
	return map[string]any{"ok": true, "binding": map[string]any{"script_set_id": req.ScriptSetID}}, nil
}

func TestBindRefusesAScriptWhoseProductFactsChanged(t *testing.T) {
	m, products, _ := createdManager(t)
	control := &bindControlStub{}
	m.control = control
	products.products[0].CurrentPrice = &domain.AIPriceContext{Amount: "149000", Currency: "VND"}
	_, err := m.Bind(context.Background(), "t1", "s1")
	if !errors.Is(err, domain.ErrMerchantFactsChanged) || control.binds != 0 {
		t.Fatalf("err = %v, binds = %d", err, control.binds)
	}
}

func TestBindStillBindsWhenOnlyTheStockChanged(t *testing.T) {
	m, products, _ := createdManager(t)
	control := &bindControlStub{}
	m.control = control
	quantity := 1
	products.products[0].CurrentInventory = &domain.AIInventoryContext{Source: "shop", AvailableQuantity: &quantity}
	if _, err := m.Bind(context.Background(), "t1", "s1"); err != nil || control.binds != 1 {
		t.Fatalf("err = %v, binds = %d", err, control.binds)
	}
}

func TestBindStillBindsAScriptCreatedBeforeTheFingerprintExisted(t *testing.T) {
	m, products, repo := createdManager(t)
	control := &bindControlStub{}
	m.control = control
	delete(repo.script, merchantFactsFingerprintKey)
	products.products[0].CurrentPrice = &domain.AIPriceContext{Amount: "1", Currency: "VND"}
	if _, err := m.Bind(context.Background(), "t1", "s1"); err != nil || control.binds != 1 {
		t.Fatalf("err = %v, binds = %d", err, control.binds)
	}
}

// ---- BindIfApproved and the prepare consumer ----

// bindCountingRuntime counts the binds that reach the Runtime and can fail them.
type bindCountingRuntime struct {
	*find1Runtime
	binds   int
	bindErr error
}

func (r *bindCountingRuntime) BindScriptSet(ctx context.Context, sessionID string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	r.binds++
	if r.bindErr != nil {
		return nil, r.bindErr
	}
	return r.find1Runtime.BindScriptSet(ctx, sessionID, req)
}

// approvalAuthoring serves a one-product script set whose item has the given state.
type approvalAuthoring struct {
	merchantAuthoringStub
	state string
}

func (a *approvalAuthoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return map[string]any{
		"id":             "set-1",
		"merchant_scope": map[string]any{"tenant_id": "tenant-1", "business_session_id": "stream-1"},
		"product_ids":    []any{"product-1"},
		"items":          map[string]any{"product-1": map[string]any{"state": a.state}},
	}, nil
}

type scriptFirstFixture struct {
	*find1Fixture
	runtime   *bindCountingRuntime
	authoring *approvalAuthoring
	bindings  *lifecycleNotifierStub
	manager   *merchantPreparationManager
}

// newScriptFirstFixture is the production wiring of a P0 stream whose script was approved before the avatar
// connected: the prepare consumer carries the manager as its Binder.
func newScriptFirstFixture() *scriptFirstFixture {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	runtime := &bindCountingRuntime{find1Runtime: &find1Runtime{p0RuntimeProvider: f.provider, receiptProducts: []any{
		map[string]any{"product_id": "product-1", "approved_version_id": "version-7"},
	}}}
	f.control = NewAIRuntimeControlUsecase(f.repo, f.repo, runtime, AIRuntimeControlOptions{})
	f.repo.script = map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-1"}}
	authoring := &approvalAuthoring{state: "APPROVED"}
	bindings := &lifecycleNotifierStub{}
	manager := NewMerchantPreparationManager(f.products, f.control, f.repo, authoring, MerchantPreparationOptions{Readiness: bindings}).(*merchantPreparationManager)
	f.consumer = NewRuntimeLifecycleConsumer(f.control, f.notifier, RuntimeLifecycleOptions{
		CatalogPreparer: NewDefaultRuntimeCatalogPreparer(f.products, f.control, RuntimeCatalogPreparerOptions{SessionRepo: f.repo}),
		Sessions:        f.repo,
		Binder:          manager,
	})
	return &scriptFirstFixture{find1Fixture: f, runtime: runtime, authoring: authoring, bindings: bindings, manager: manager}
}

func (f *scriptFirstFixture) prepare(t *testing.T, id string) error {
	t.Helper()
	return f.consumer.Handle(context.Background(), prepareEvent(id))
}

func TestApprovedScriptIsBoundWhenTheAvatarBecomesActive(t *testing.T) {
	f := newScriptFirstFixture()
	if err := f.prepare(t, "event-1"); err != nil {
		t.Fatal(err)
	}
	evidence, _ := f.repo.session.Metadata[executioncontract.MerchantBindingKey].(map[string]any)
	if evidence["generation"] != f.repo.session.ID || evidence["script_set_id"] != "set-1" {
		t.Fatalf("binding evidence = %#v", evidence)
	}
}

func TestApprovedScriptBindTriggersReadinessForTheCurrentGeneration(t *testing.T) {
	f := newScriptFirstFixture()
	if err := f.prepare(t, "event-1"); err != nil {
		t.Fatal(err)
	}
	if f.bindings.ready == nil || f.bindings.ready.Generation != f.repo.session.ID {
		t.Fatalf("readiness trigger = %+v", f.bindings.ready)
	}
}

func TestBindIfApprovedBindsExactlyOnceAcrossRedeliveries(t *testing.T) {
	f := newScriptFirstFixture()
	for _, id := range []string{"event-1", "event-1", "late-event"} {
		if err := f.prepare(t, id); err != nil {
			t.Fatal(err)
		}
	}
	if f.runtime.binds != 1 || f.provider.starts != 1 {
		t.Fatalf("runtime binds = %d, starts = %d", f.runtime.binds, f.provider.starts)
	}
}

func TestRedeliveryAfterABindEvidenceStillTriggersReadiness(t *testing.T) {
	f := newScriptFirstFixture()
	if err := f.prepare(t, "event-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.prepare(t, "event-1"); err != nil || f.notifier.ready == nil || f.notifier.ready.Generation != f.repo.session.ID {
		t.Fatalf("err = %v, ready = %+v", err, f.notifier.ready)
	}
}

func TestBindIfApprovedRefusesAStaleGenerationAndRecordsNoEvidence(t *testing.T) {
	f := newScriptFirstFixture()
	f.runtime.staleGeneration = true
	if err := f.prepare(t, "event-1"); err != nil {
		t.Fatalf("a permanent refusal must be acknowledged: %v", err)
	}
	if f.repo.session.Metadata[executioncontract.MerchantBindingKey] != nil {
		t.Fatalf("evidence recorded for a stale generation: %#v", f.repo.session.Metadata)
	}
}

func TestStaleGenerationBindIsReportedByBindIfApproved(t *testing.T) {
	f := newScriptFirstFixture()
	if _, err := f.control.StartSession(context.Background(), "tenant-1", "stream-1", "owner", "k", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	f.runtime.staleGeneration = true
	if err := f.manager.BindIfApproved(context.Background(), "tenant-1", "stream-1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("err = %v", err)
	}
}

func TestBindIfApprovedDoesNothingWhileAProductIsNotApproved(t *testing.T) {
	for _, state := range []string{"", "DRAFT", "SUBMITTED"} {
		t.Run("state "+state, func(t *testing.T) {
			f := newScriptFirstFixture()
			f.authoring.state = state
			if err := f.prepare(t, "event-1"); err != nil || f.runtime.binds != 0 {
				t.Fatalf("err = %v, binds = %d", err, f.runtime.binds)
			}
		})
	}
}

func TestStreamStaysPreparingWhenTheScriptIsNotApproved(t *testing.T) {
	f := newScriptFirstFixture()
	f.authoring.state = "DRAFT"
	if err := f.prepare(t, "event-1"); err != nil {
		t.Fatal(err)
	}
	if f.notifier.ready != nil || f.notifier.failed != nil || f.repo.session.Status != domain.AIRuntimeSessionStatusActive {
		t.Fatalf("ready = %+v, failed = %+v, status = %s", f.notifier.ready, f.notifier.failed, f.repo.session.Status)
	}
}

func TestBindIfApprovedWithoutAScriptDoesNothing(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.script = nil
	if err := f.prepare(t, "event-1"); err != nil || f.runtime.binds != 0 {
		t.Fatalf("err = %v, binds = %d", err, f.runtime.binds)
	}
}

func TestBindIfApprovedOfAScriptWithoutProductsDoesNothing(t *testing.T) {
	f := newScriptFirstFixture()
	f.manager.authoring = emptyScriptSetAuthoring{}
	if err := f.prepare(t, "event-1"); err != nil || f.runtime.binds != 0 {
		t.Fatalf("err = %v, binds = %d", err, f.runtime.binds)
	}
}

type emptyScriptSetAuthoring struct{ merchantAuthoringStub }

func (emptyScriptSetAuthoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return map[string]any{
		"id":             "set-1",
		"merchant_scope": map[string]any{"tenant_id": "tenant-1", "business_session_id": "stream-1"},
		"product_ids":    []any{},
	}, nil
}

func TestTransientBindFailureIsReturnedSoTheBrokerRedelivers(t *testing.T) {
	failures := map[string]error{
		"runtime 503":     &AIRuntimeHTTPError{StatusCode: 503},
		"runtime 500":     &AIRuntimeHTTPError{StatusCode: 500},
		"runtime 429":     &AIRuntimeHTTPError{StatusCode: 429},
		"runtime 408":     &AIRuntimeHTTPError{StatusCode: 408},
		"transport":       errors.New("dial tcp: connection refused"),
		"unavailable":     domain.ErrAIRuntimeUnavailable,
		"deadline":        context.DeadlineExceeded,
		"wrapped runtime": fmt.Errorf("attach: %w", &AIRuntimeHTTPError{StatusCode: 502}),
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			f := newScriptFirstFixture()
			f.runtime.bindErr = failure
			if err := f.prepare(t, "event-1"); err == nil {
				t.Fatal("a transient failure was acknowledged")
			}
		})
	}
}

func TestPermanentBindFailureIsAcknowledgedSoItDoesNotLoopForever(t *testing.T) {
	failures := map[string]error{
		"runtime 409":       &AIRuntimeHTTPError{StatusCode: 409},
		"runtime 422":       &AIRuntimeHTTPError{StatusCode: 422},
		"runtime 404":       &AIRuntimeHTTPError{StatusCode: 404},
		"runtime 403":       &AIRuntimeHTTPError{StatusCode: 403},
		"invalid state":     domain.ErrAIRuntimeInvalidTransition,
		"validation":        fmt.Errorf("%w: bad scope", domain.ErrValidation),
		"scope mismatch":    fmt.Errorf("%w: script set tenant scope mismatch", domain.ErrAIRuntimeInvalidTransition),
		"facts changed":     domain.ErrMerchantFactsChanged,
		"session not found": domain.ErrAIRuntimeSessionNotFound,
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			f := newScriptFirstFixture()
			f.runtime.bindErr = failure
			if err := f.prepare(t, "event-1"); err != nil {
				t.Fatalf("a permanent failure was returned for redelivery: %v", err)
			}
		})
	}
}

func TestBindRetriesOnRedeliveryAfterATransientFailure(t *testing.T) {
	f := newScriptFirstFixture()
	f.runtime.bindErr = &AIRuntimeHTTPError{StatusCode: 503}
	if err := f.prepare(t, "event-1"); err == nil {
		t.Fatal("transient failure acknowledged")
	}
	f.runtime.bindErr = nil
	if err := f.prepare(t, "event-1"); err != nil || f.repo.session.Metadata[executioncontract.MerchantBindingKey] == nil {
		t.Fatalf("err = %v, metadata = %#v", err, f.repo.session.Metadata)
	}
}

func TestBindIfApprovedRefusesAScriptWhoseFactsChangedAndAcknowledgesIt(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.script[merchantFactsFingerprintKey] = map[string]any{"stable": "sha256:other", "facts_version": "x"}
	if err := f.prepare(t, "event-1"); err != nil || f.runtime.binds != 0 {
		t.Fatalf("err = %v, runtime binds = %d", err, f.runtime.binds)
	}
}

func TestBindIfApprovedReportsFactsChangedToItsCaller(t *testing.T) {
	f := newScriptFirstFixture()
	if _, err := f.control.StartSession(context.Background(), "tenant-1", "stream-1", "owner", "k", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	f.repo.script[merchantFactsFingerprintKey] = map[string]any{"stable": "sha256:other", "facts_version": "x"}
	if err := f.manager.BindIfApproved(context.Background(), "tenant-1", "stream-1"); !errors.Is(err, domain.ErrMerchantFactsChanged) {
		t.Fatalf("err = %v", err)
	}
}

func TestConsumerWithoutABinderKeepsTheOldBehavior(t *testing.T) {
	f := newScriptFirstFixture()
	f.consumer = NewRuntimeLifecycleConsumer(f.control, f.notifier, RuntimeLifecycleOptions{
		CatalogPreparer: NewDefaultRuntimeCatalogPreparer(f.products, f.control, RuntimeCatalogPreparerOptions{SessionRepo: f.repo}),
		Sessions:        f.repo,
	})
	if err := f.prepare(t, "event-1"); err != nil || f.runtime.binds != 0 {
		t.Fatalf("err = %v, binds = %d", err, f.runtime.binds)
	}
}

// ---- the script half of PrepareCheck ----

func scriptCheck(report *domain.PrepareCheckReport, id string) domain.PrepareCheck {
	for _, check := range report.Checks {
		if check.ID == id {
			return check
		}
	}
	return domain.PrepareCheck{ID: id, Code: "absent"}
}

func TestPrepareCheckPassesWhenEverythingIsReady(t *testing.T) {
	f := newScriptFirstFixture()
	report, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1")
	if err != nil || !report.OK {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
}

func TestPrepareCheckReportsAMissingScript(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.script = nil
	report, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1")
	if got := scriptCheck(report, "script_approved"); err != nil || got.OK || got.Code != "script_missing" || report.OK {
		t.Fatalf("check = %+v, ok = %v, err = %v", got, report.OK, err)
	}
}

func TestPrepareCheckReportsAnUnapprovedScript(t *testing.T) {
	f := newScriptFirstFixture()
	f.authoring.state = "DRAFT"
	report, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1")
	if got := scriptCheck(report, "script_approved"); err != nil || got.OK || got.Code != "script_not_approved" || report.OK {
		t.Fatalf("check = %+v, ok = %v, err = %v", got, report.OK, err)
	}
}

func TestPrepareCheckBlocksOnChangedProductFacts(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.script[merchantFactsFingerprintKey] = map[string]any{"stable": "sha256:other", "facts_version": "x"}
	report, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1")
	if got := scriptCheck(report, "merchant_facts"); err != nil || got.OK || got.Code != "merchant_facts_changed" || report.OK {
		t.Fatalf("check = %+v, ok = %v, err = %v", got, report.OK, err)
	}
}

func TestPrepareCheckOnlyWarnsWhenTheStockChanged(t *testing.T) {
	m, products, _ := createdManager(t)
	m.control = &prepareCheckControlStub{report: &domain.PrepareCheckReport{ScriptRequired: true}}
	m.authoring = &createdSetAuthoring{generationAuthoring: m.authoring.(*generationAuthoring)}
	quantity := 1
	products.products[0].CurrentInventory = &domain.AIInventoryContext{Source: "shop", AvailableQuantity: &quantity}
	report, err := m.PrepareCheck(context.Background(), "t1", "s1")
	got := scriptCheck(report, "merchant_facts")
	if err != nil || !got.OK || got.Code != "merchant_facts_updated" || !report.OK {
		t.Fatalf("check = %+v, ok = %v, err = %v", got, report.OK, err)
	}
}

// prepareCheckControlStub answers only the control half of PrepareCheck.
type prepareCheckControlStub struct {
	domain.AIRuntimeControlUsecase
	report *domain.PrepareCheckReport
}

func (s *prepareCheckControlStub) PrepareChecks(context.Context, string, string) (*domain.PrepareCheckReport, error) {
	copied := *s.report
	copied.Checks = append([]domain.PrepareCheck(nil), s.report.Checks...)
	return &copied, nil
}

// createdSetAuthoring serves the approved set the generation fake created.
type createdSetAuthoring struct{ *generationAuthoring }

func (a *createdSetAuthoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return map[string]any{
		"id":             "set-1",
		"merchant_scope": map[string]any{"tenant_id": "t1", "business_session_id": "s1"},
		"product_ids":    []any{"zeta", "alpha"},
		"items": map[string]any{
			"zeta":  map[string]any{"state": "APPROVED"},
			"alpha": map[string]any{"state": "APPROVED"},
		},
	}, nil
}

func TestPrepareCheckSkipsTheScriptForALegacyStream(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.binding.CatalogPreparationMode = domain.CatalogPreparationModeLegacy
	f.repo.script = nil
	report, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1")
	if got := scriptCheck(report, "script_approved"); err != nil || got.Code != "absent" || !report.OK {
		t.Fatalf("check = %+v, ok = %v, err = %v", got, report.OK, err)
	}
}

func TestPrepareCheckOfAnUnknownStreamIsNotFound(t *testing.T) {
	f := newScriptFirstFixture()
	f.repo.binding = nil
	if _, err := f.manager.PrepareCheck(context.Background(), "tenant-1", "stream-1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrepareCheckWithAControlThatCannotCheckIsUnavailable(t *testing.T) {
	m, _, _ := newGenerationManager(t, nil)
	if _, err := m.PrepareCheck(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// ---- Create: a script replaced before go-live must not leave the old one bound ----

func createWithBinding(t *testing.T, status string) *memoryRuntimeControlRepo {
	t.Helper()
	m, _, repo := newGenerationManager(t, fingerprintProducts())
	repo.streamStatus = status
	repo.session.Metadata[executioncontract.MerchantBindingKey] = map[string]any{"script_set_id": "set-0"}
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestCreateBeforeGoLiveDropsTheReplacedBinding(t *testing.T) {
	for _, status := range []string{"preparing", "ready"} {
		t.Run(status, func(t *testing.T) {
			repo := createWithBinding(t, status)
			if binding := repo.session.Metadata[executioncontract.MerchantBindingKey]; binding != nil {
				t.Fatalf("binding kept = %#v", binding)
			}
		})
	}
}

func TestCreateDuringTheLiveKeepsTheBindingItIsSpeaking(t *testing.T) {
	for _, status := range []string{"live", "paused"} {
		t.Run(status, func(t *testing.T) {
			repo := createWithBinding(t, status)
			if repo.session.Metadata[executioncontract.MerchantBindingKey] == nil {
				t.Fatal("binding dropped during the live")
			}
		})
	}
}

func TestGetTellsTheScreenWhenAPriceChangedAfterTheScriptWasMade(t *testing.T) {
	m, products, _ := createdManager(t)
	products.products[0].CurrentPrice = &domain.AIPriceContext{Amount: "149000", Currency: "VND"}
	set, err := m.Get(context.Background(), "t1", "s1")
	if err != nil || set["facts_changed"] != true {
		t.Fatalf("set = %#v, err = %v", set, err)
	}
}

func TestGetOfAnUnchangedCatalogSaysNothingChanged(t *testing.T) {
	m, _, _ := createdManager(t)
	set, err := m.Get(context.Background(), "t1", "s1")
	if err != nil || set["facts_changed"] != nil {
		t.Fatalf("set = %#v, err = %v", set, err)
	}
}
