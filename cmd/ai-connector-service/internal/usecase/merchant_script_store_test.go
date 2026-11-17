package usecase

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// A session that predates session_script_preparation: the script pointers are only in the runtime metadata.
func newLegacyManager(t *testing.T, products []domain.AIProductContext) (*merchantPreparationManager, *generationAuthoring, *memoryRuntimeControlRepo) {
	t.Helper()
	m, auth, repo := newGenerationManager(t, products)
	repo.script = nil
	repo.session.Metadata = map[string]any{
		"merchant_preparation":       map[string]any{"script_set_id": "set-1"},
		"merchant_generation_budget": map[string]any{"request_key": "old", "used": 3, "target_seconds": 360},
	}
	return m, auth, repo
}

func preparationSetID(state map[string]any) any {
	prep, _ := state["merchant_preparation"].(map[string]any)
	return prep["script_set_id"]
}

func TestScriptMetaMergesStoreStateWithRuntimeBinding(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	binding := map[string]any{"script_set_id": "set-1"}
	repo.session.Metadata = map[string]any{executioncontract.MerchantBindingKey: binding, "catalog_preparation": "x"}
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	want := map[string]any{
		"merchant_preparation":               map[string]any{"script_set_id": "set-1"},
		executioncontract.MerchantBindingKey: binding,
	}
	if err != nil || !reflect.DeepEqual(meta, want) {
		t.Fatalf("meta = %#v, err = %v", meta, err)
	}
}

func TestScriptMetaPrefersStoreOverLegacyKeys(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.script["merchant_generation_budget"] = map[string]any{"used": 1}
	repo.session.Metadata = map[string]any{"merchant_generation_budget": map[string]any{"used": 3}}
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	if err != nil || generationBudgetUsed(meta) != 1 {
		t.Fatalf("used = %d, err = %v", generationBudgetUsed(meta), err)
	}
}

func TestScriptMetaWithoutStoreRowOrLegacyKeysHasNoScriptKeys(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.script = nil
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	if err != nil || len(meta) != 0 {
		t.Fatalf("meta = %#v, err = %v", meta, err)
	}
}

func TestScriptMetaWithoutARuntimeRowReadsTheStoreAndHasNoBinding(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	meta, err := m.scriptMeta(context.Background(), "t1", "s1")
	want := map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-1"}}
	if err != nil || !reflect.DeepEqual(meta, want) {
		t.Fatalf("meta = %#v, err = %v", meta, err)
	}
}

func TestGetAdoptsLegacySessionAndReturnsItsSet(t *testing.T) {
	m, _, _ := newLegacyManager(t, nil)
	set, err := m.Get(context.Background(), "t1", "s1")
	if err != nil || set["id"] != "set-1" {
		t.Fatalf("set = %v, err = %v", set["id"], err)
	}
}

func TestGetAdoptCopiesLegacyKeysIntoTheStore(t *testing.T) {
	m, _, repo := newLegacyManager(t, nil)
	if _, err := m.Get(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"merchant_preparation":       map[string]any{"script_set_id": "set-1"},
		"merchant_generation_budget": map[string]any{"request_key": "old", "used": 3, "target_seconds": 360},
	}
	if !reflect.DeepEqual(repo.script, want) {
		t.Fatalf("store = %#v", repo.script)
	}
}

func TestGetAdoptLeavesTheLegacyMetadataUntouched(t *testing.T) {
	m, _, repo := newLegacyManager(t, nil)
	before := map[string]any{}
	for key, value := range repo.session.Metadata {
		before[key] = value
	}
	if _, err := m.Get(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(repo.session.Metadata, before) {
		t.Fatalf("runtime metadata changed: %#v", repo.session.Metadata)
	}
}

func TestAdoptNeverOverwritesAnExistingStoreRow(t *testing.T) {
	m, _, repo := newLegacyManager(t, nil)
	repo.script = map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-1"}}
	repo.session.Metadata["merchant_preparation"] = map[string]any{"script_set_id": "legacy-set"}
	if _, err := m.Get(context.Background(), "t1", "s1"); err != nil || preparationSetID(repo.script) != "set-1" {
		t.Fatalf("set = %v, err = %v", preparationSetID(repo.script), err)
	}
}

func TestGetWithoutStoreRowOrLegacyKeysIsNotFound(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.script = nil
	if _, err := m.Get(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestGetWithoutARuntimeRowReturnsTheSetOfTheStore(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session = nil
	set, err := m.Get(context.Background(), "t1", "s1")
	if err != nil || set["id"] != "set-1" {
		t.Fatalf("set = %v, err = %v", set["id"], err)
	}
}

func TestGetWithoutARuntimeRowOrStoreRowIsNotFound(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	repo.session, repo.script = nil, nil
	if _, err := m.Get(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptMetaPropagatesARuntimeRowReadError(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	m.sessions = failingRuntimeRowRepo{repo}
	if _, err := m.scriptMeta(context.Background(), "t1", "s1"); !errors.Is(err, errRuntimeRowDown) {
		t.Fatalf("err = %v", err)
	}
}

var errRuntimeRowDown = errors.New("runtime row read failed")

// failingRuntimeRowRepo is a store that works while the runtime row cannot be read.
type failingRuntimeRowRepo struct{ *memoryRuntimeControlRepo }

func (failingRuntimeRowRepo) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	return nil, errRuntimeRowDown
}

func TestGetWithoutScriptStoreIsUnavailable(t *testing.T) {
	m, _, repo := newGenerationManager(t, nil)
	m.sessions = struct {
		domain.AIRuntimeSessionRepository
	}{repo}
	if _, err := m.Get(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateWritesTheStoreNotTheRuntimeMetadata(t *testing.T) {
	m, _, repo := newGenerationManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	repo.script = nil
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if preparationSetID(repo.script) != "set-1" {
		t.Fatalf("store = %#v", repo.script)
	}
}

func TestCreateDoesNotWriteTheOldRuntimeMetadataKey(t *testing.T) {
	m, _, repo := newGenerationManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.session.Metadata["merchant_preparation"]; ok {
		t.Fatalf("runtime metadata = %#v", repo.session.Metadata)
	}
}

func TestCreateAdoptsLegacyBudgetBeforeItWritesTheStore(t *testing.T) {
	m, _, repo := newLegacyManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if generationBudgetUsed(repo.script) != 3 {
		t.Fatalf("a new preparation reset the spent budget: %#v", repo.script)
	}
}

func TestCreateWithoutARuntimeRowWritesTheStore(t *testing.T) {
	m, _, repo := newGenerationManager(t, []domain.AIProductContext{{ID: "zeta", Name: "Z"}})
	repo.session, repo.script = nil, nil
	if _, err := m.Create(context.Background(), "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if preparationSetID(repo.script) != "set-1" {
		t.Fatalf("store = %#v", repo.script)
	}
}

func TestLegacyBudgetStillBlocksStartGenerationBeforeTheProvider(t *testing.T) {
	m, auth, _ := newLegacyManager(t, nil)
	if _, err := m.StartGeneration(context.Background(), "t1", "s1"); !errors.Is(err, domain.ErrMerchantGenerationLimit) {
		t.Fatalf("err = %v", err)
	}
	if len(auth.starts) != 0 {
		t.Fatalf("paid calls = %d", len(auth.starts))
	}
}
