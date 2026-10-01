package usecase

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

// FIND-1 regression fixture: the production wiring of the prepare consumer
// (real control usecase + DefaultRuntimeCatalogPreparer) for a server-classified
// P0 merchant session. It uses only APIs present on the accepted baseline so
// the same tests serve as the negative control against dbab3d4.
type find1Fixture struct {
	repo     *memoryRuntimeControlRepo
	provider *p0RuntimeProvider
	control  domain.AIRuntimeControlUsecase
	notifier *lifecycleNotifierStub
	consumer *RuntimeLifecycleConsumer
	products *fakeAIContextRepository
}

func newFIND1Fixture(mode string) *find1Fixture {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", CatalogPreparationMode: mode,
		AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	provider := &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
		capabilities: domain.AIRuntimeCapabilities{
			Version:   executioncontract.Version,
			Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"},
		},
	}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	products := &fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Raw catalog product"}}}
	preparer := NewDefaultRuntimeCatalogPreparer(products, control, RuntimeCatalogPreparerOptions{SessionRepo: repo})
	notifier := &lifecycleNotifierStub{}
	return &find1Fixture{
		repo: repo, provider: provider, control: control, notifier: notifier, products: products,
		consumer: NewRuntimeLifecycleConsumer(control, notifier, RuntimeLifecycleOptions{CatalogPreparer: preparer}),
	}
}

func prepareEvent(id string) eventbus.Event {
	return eventbus.Event{EventID: id, EventType: TopicStreamPrepareRequested, TenantID: "tenant-1", SessionID: "stream-1"}
}

func TestFIND1P0PrepareWaitsForApprovedBindingInsteadOfFailing(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if f.notifier.failed != nil {
		t.Fatalf("P0 session without binding was failed: %+v", f.notifier.failed)
	}
	if f.notifier.ready != nil {
		t.Fatalf("P0 session without approved binding was reported ready: %+v", f.notifier.ready)
	}
	if f.repo.session == nil || f.repo.session.Status != domain.AIRuntimeSessionStatusActive || len(f.provider.stopped) != 0 {
		t.Fatalf("P0 runtime must stay active while awaiting binding: %+v stopped=%v", f.repo.session, f.provider.stopped)
	}
	if f.repo.session.Metadata["execution_contract"] != executioncontract.Version || f.repo.session.Metadata["catalog_preparation"] != nil {
		t.Fatalf("P0 runtime must run the execution contract without raw catalog preparation: %+v", f.repo.session.Metadata)
	}
	// Duplicate delivery of the same event is a replay, not a second runtime.
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil || f.provider.starts != 1 || f.notifier.failed != nil {
		t.Fatalf("duplicate event: err=%v starts=%d failed=%+v", err, f.provider.starts, f.notifier.failed)
	}
}

func TestFIND1LatePrepareEventAdoptsExistingRuntime(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	// Studio started the runtime with its own Idempotency-Key before the
	// broker delivered the prepare event.
	if _, err := f.control.StartSession(context.Background(), "tenant-1", "stream-1", "owner-1", "studio-key", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := f.consumer.Handle(context.Background(), prepareEvent("late-event")); err != nil {
		t.Fatalf("late event Handle() error = %v", err)
	}
	if f.notifier.failed != nil || f.provider.starts != 1 || len(f.provider.stopped) != 0 {
		t.Fatalf("late event must adopt the matching runtime: failed=%+v starts=%d stopped=%v", f.notifier.failed, f.provider.starts, f.provider.stopped)
	}
}

func TestFIND1PrepareDuringConcurrentStartRetriesWithoutFailing(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeMerchantPreparationRequired)
	f.repo.session = &domain.AIRuntimeSession{
		ID: "mapping-1", TenantID: "tenant-1", StreamSessionID: "stream-1",
		IdempotencyKey: "other-start", RequestHash: "other", Status: domain.AIRuntimeSessionStatusStarting,
	}
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err == nil {
		t.Fatal("a start still in progress must be retried by the broker")
	}
	if f.notifier.failed != nil || f.provider.starts != 0 {
		t.Fatalf("concurrent start must not fail the session or start another runtime: failed=%+v starts=%d", f.notifier.failed, f.provider.starts)
	}
}

func TestFIND1LegacyPrepareStillUsesRawCatalogAndMarksReady(t *testing.T) {
	f := newFIND1Fixture(domain.CatalogPreparationModeLegacy)
	if err := f.consumer.Handle(context.Background(), prepareEvent("event-1")); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if f.notifier.failed != nil || f.notifier.ready == nil || f.repo.session.Metadata["catalog_preparation"] == nil {
		t.Fatalf("legacy preparation changed: ready=%+v failed=%+v metadata=%+v", f.notifier.ready, f.notifier.failed, f.repo.session.Metadata)
	}
}
