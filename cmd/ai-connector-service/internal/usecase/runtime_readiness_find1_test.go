package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

// find1Runtime answers bind and execution reads the way the Python Runtime
// does: a bind receipt lists approved versions, and execution state carries
// the generation the runtime was started with (or a stale one on demand).
type find1Runtime struct {
	*p0RuntimeProvider
	receiptProducts []any
	staleGeneration bool
}

func (r *find1Runtime) BindScriptSet(_ context.Context, sessionID string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	return map[string]any{"ok": true, "session_id": sessionID, "binding": map[string]any{
		"script_set_id": req.ScriptSetID, "products": r.receiptProducts,
	}}, nil
}

func (r *find1Runtime) GetExecution(_ context.Context, sessionID string) (executioncontract.State, executioncontract.Capabilities, error) {
	identity := r.identity
	identity.RuntimeSessionID = sessionID
	if r.staleGeneration {
		identity.Generation = "previous-generation"
	}
	return executioncontract.State{Identity: identity, Phase: executioncontract.Preparing}, executioncontract.Capabilities{Version: executioncontract.Version}, nil
}

type find1Authoring struct{ merchantAuthoringStub }

func (find1Authoring) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return map[string]any{
		"id":             "set-1",
		"merchant_scope": map[string]any{"tenant_id": "tenant-1", "business_session_id": "stream-1"},
		"product_ids":    []any{"product-1"},
	}, nil
}

type bindFixture struct {
	*find1Fixture
	runtime  *find1Runtime
	manager  MerchantPreparationManager
	bindings *lifecycleNotifierStub
}

// newBindFixture starts the P0 runtime through the prepare consumer, then
// wires merchant preparation with a readiness trigger, as main.go does.
func newBindFixture(t *testing.T) *bindFixture {
	t.Helper()
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	runtime := &find1Runtime{p0RuntimeProvider: f.provider, receiptProducts: []any{
		map[string]any{"product_id": "product-1", "approved_version_id": "version-7", "spoken_text": "approved"},
	}}
	f.control = NewAIRuntimeControlUsecase(f.repo, f.repo, runtime, AIRuntimeControlOptions{})
	f.consumer = NewRuntimeLifecycleConsumer(f.control, f.notifier, RuntimeLifecycleOptions{
		CatalogPreparer: NewDefaultRuntimeCatalogPreparer(f.products, f.control, RuntimeCatalogPreparerOptions{SessionRepo: f.repo}),
		Sessions:        f.repo,
	})
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatal(err)
	}
	f.repo.script = map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-1"}}
	bindings := &lifecycleNotifierStub{}
	manager := NewMerchantPreparationManager(f.products, f.control, f.repo, find1Authoring{}, MerchantPreparationOptions{Readiness: bindings})
	return &bindFixture{find1Fixture: f, runtime: runtime, manager: manager, bindings: bindings}
}

func TestFIND1ApprovedBindRecordsEvidenceAndTriggersReadinessForCurrentGeneration(t *testing.T) {
	f := newBindFixture(t)
	if f.notifier.ready != nil {
		t.Fatal("READY triggered before any approved binding")
	}
	if _, err := f.manager.Bind(context.Background(), "tenant-1", "stream-1"); err != nil {
		t.Fatalf("Bind() error = %v", err)
	}
	session := f.repo.session
	evidence, _ := session.Metadata[executioncontract.MerchantBindingKey].(map[string]any)
	if evidence["generation"] != session.ID || evidence["runtime_session_id"] != session.RuntimeSessionID ||
		evidence["approved_versions"].(map[string]string)["product-1"] != "version-7" {
		t.Fatalf("binding evidence = %#v", evidence)
	}
	if f.bindings.ready == nil || f.bindings.ready.Generation != session.ID || f.bindings.ready.AISessionID != session.RuntimeSessionID {
		t.Fatalf("readiness trigger = %+v", f.bindings.ready)
	}
	// A late or redelivered prepare event after binding re-triggers the same
	// generation without starting another runtime.
	if err := f.consumer.Handle(context.Background(), prepareEvent("late-event")); err != nil {
		t.Fatal(err)
	}
	if f.notifier.ready == nil || f.notifier.ready.Generation != session.ID || f.provider.starts != 1 || f.notifier.failed != nil {
		t.Fatalf("late event after bind: ready=%+v starts=%d failed=%+v", f.notifier.ready, f.provider.starts, f.notifier.failed)
	}
}

func TestFIND1BindRecordsNoEvidenceForUnapprovedReceiptOrStaleGeneration(t *testing.T) {
	for name, mutate := range map[string]func(*find1Runtime){
		"missing approved version": func(r *find1Runtime) { r.receiptProducts = []any{map[string]any{"product_id": "product-1"}} },
		"foreign product": func(r *find1Runtime) {
			r.receiptProducts = []any{map[string]any{"product_id": "other", "approved_version_id": "v"}}
		},
		"empty receipt":    func(r *find1Runtime) { r.receiptProducts = nil },
		"stale generation": func(r *find1Runtime) { r.staleGeneration = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newBindFixture(t)
			mutate(f.runtime)
			if _, err := f.manager.Bind(context.Background(), "tenant-1", "stream-1"); err == nil {
				t.Fatal("Bind() accepted")
			}
			if f.repo.session.Metadata[executioncontract.MerchantBindingKey] != nil || f.bindings.ready != nil {
				t.Fatalf("evidence recorded: %#v ready=%+v", f.repo.session.Metadata, f.bindings.ready)
			}
		})
	}
}

func TestFIND1StopWhileStartingIsRetriedAndActiveRuntimeIsStopped(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	f.repo.session = &domain.AIRuntimeSession{ID: "mapping-1", TenantID: "tenant-1", StreamSessionID: "stream-1", Status: domain.AIRuntimeSessionStatusStarting}
	failed := eventbus.Event{EventType: TopicStreamFailed, TenantID: "tenant-1", SessionID: "stream-1"}
	if err := f.consumer.Handle(context.Background(), failed); !errors.Is(err, domain.ErrAIRuntimeOperationPending) {
		t.Fatalf("stop during start must be retried, got %v", err)
	}
	f.repo.session = nil
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatal(err)
	}
	if err := f.consumer.Handle(context.Background(), failed); err != nil || f.repo.session.Status != domain.AIRuntimeSessionStatusStopped || len(f.provider.stopped) != 1 {
		t.Fatalf("timeout/failed stream did not clean up runtime: err=%v status=%s stopped=%v", err, f.repo.session.Status, f.provider.stopped)
	}
}

func TestFIND1RuntimeStartedForEndedStreamIsStopped(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	f.consumer = NewRuntimeLifecycleConsumer(f.control, f.notifier, RuntimeLifecycleOptions{
		CatalogPreparer: NewDefaultRuntimeCatalogPreparer(f.products, f.control, RuntimeCatalogPreparerOptions{SessionRepo: f.repo}),
		Sessions:        endingRepo{f.repo},
	})
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatal(err)
	}
	if f.repo.session.Status != domain.AIRuntimeSessionStatusStopped || len(f.provider.stopped) != 1 {
		t.Fatalf("orphaned runtime for canceled stream: %+v", f.repo.session)
	}
}

// endingRepo lets StartSession see a preparing stream, then reports the
// stream canceled on the consumer's post-start re-read.
type endingRepo struct{ *memoryRuntimeControlRepo }

func (r endingRepo) GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	binding, err := r.memoryRuntimeControlRepo.GetStreamBinding(ctx, tenantID, streamSessionID)
	if binding != nil {
		binding.StreamStatus = "canceled"
	}
	return binding, err
}

func TestFIND1ReadyRejectionStopsRuntimeOnlyWhenStreamLeftPreparing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusConflict) }))
	defer server.Close()
	for name, canceled := range map[string]bool{"evidence missing, still preparing": false, "stream canceled meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			f := newFIND1Fixture(domain.CatalogPreparationModeLegacy)
			var later domain.AIRuntimeSessionRepository = f.repo
			if canceled {
				later = endingRepo{f.repo}
			}
			// Legacy classification drives the ready callback; the answer is 409.
			consumer := NewRuntimeLifecycleConsumer(f.control, NewHTTPStreamRuntimeNotifier(server.URL, "secret", 0), RuntimeLifecycleOptions{
				CatalogPreparer: NewDefaultRuntimeCatalogPreparer(f.products, f.control, RuntimeCatalogPreparerOptions{SessionRepo: f.repo}),
				Sessions:        postStartView{later, f.repo},
			})
			if err := consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
				t.Fatal(err)
			}
			if stopped := len(f.provider.stopped) == 1; stopped != canceled {
				t.Fatalf("stops = %v, canceled = %v", f.provider.stopped, canceled)
			}
		})
	}
}

// postStartView answers the first post-start re-read with a preparing stream
// and later re-reads from view, isolating the 409 decision.
type postStartView struct {
	view domain.AIRuntimeSessionRepository
	*memoryRuntimeControlRepo
}

func (v postStartView) GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	if v.memoryRuntimeControlRepo.session != nil && v.memoryRuntimeControlRepo.session.Metadata["catalog_preparation"] != nil {
		return v.view.GetStreamBinding(ctx, tenantID, streamSessionID)
	}
	return v.memoryRuntimeControlRepo.GetStreamBinding(ctx, tenantID, streamSessionID)
}

func TestFIND1RejectedCallbackIsFinalAndOtherFailuresRetry(t *testing.T) {
	status := http.StatusConflict
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	notifier := NewHTTPStreamRuntimeNotifier(server.URL, "secret", 0)
	if err := notifier.MarkRuntimeReady(context.Background(), StreamRuntimeReadyNotification{}); !errors.Is(err, ErrStreamCallbackRejected) {
		t.Fatalf("409 = %v", err)
	}
	control := &lifecycleControlStub{startErr: errors.New("runtime unavailable")}
	consumer := NewRuntimeLifecycleConsumer(control, notifier, RuntimeLifecycleOptions{})
	if err := consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatalf("a rejected failure callback must be acknowledged: %v", err)
	}
	status = http.StatusBadGateway
	if err := consumer.Handle(context.Background(), prepareEvent("event-1")); err == nil {
		t.Fatal("an undelivered failure callback must be retried")
	}
}
