package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type merchantAuthoringStub struct{}

func (merchantAuthoringStub) CreateMerchantScriptSet(context.Context, map[string]any) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) GetMerchantScriptSet(context.Context, string) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) SaveMerchantDraft(context.Context, string, string, map[string]any) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) SubmitMerchantDraft(context.Context, string, string) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) ApproveMerchantScriptSet(context.Context, string, string, map[string]any) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) StartMerchantGeneration(context.Context, string, map[string]any) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) GetMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func (merchantAuthoringStub) CancelMerchantGeneration(context.Context, string, string) (map[string]any, error) {
	return nil, domain.ErrAIRuntimeUnavailable
}

func TestMerchantPreparationRejectsEmptyCatalog(t *testing.T) {
	manager := NewMerchantPreparationManager(
		&fakeAIContextRepository{},
		&runtimeCatalogControlStub{},
		nil,
		merchantAuthoringStub{},
		MerchantPreparationOptions{},
	)
	_, err := manager.Create(context.Background(), "tenant-1", "session-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Create() error = %v, want empty catalog validation error", err)
	}
}

func TestMerchantFactsRejectsUnsupportedCurrency(t *testing.T) {
	_, _, _, _, err := merchantFacts([]domain.AIProductContext{{
		ID: "product-1", Name: "Áo Livento",
		CurrentPrice: &domain.AIPriceContext{Amount: "9", Currency: "USD"},
	}}, time.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "unsupported currency") {
		t.Fatalf("merchantFacts() error = %v, want unsupported currency rejection", err)
	}
}

func TestMerchantFactsPreservesIdentityAndOmitsUnknownOrExpiredFacts(t *testing.T) {
	expired := time.Now().UTC().Add(-time.Minute)
	facts, factsVersion, promotionVersion, validUntil, err := merchantFacts([]domain.AIProductContext{{
		ID: "product-internal-1", Name: "Áo Livento",
		LivePromotion: &domain.AILivePromotionContext{
			PromotionText: "Đã hết hạn", PromotionValidUntil: &expired,
		},
	}}, time.Now().UTC())
	if err != nil {
		t.Fatalf("merchantFacts() error = %v", err)
	}
	fact := facts["product-internal-1"]
	if fact["product_name"] != "Áo Livento" || fact["source_version"] == "" {
		t.Fatalf("fact = %#v, want internal identity and source version", fact)
	}
	if _, ok := fact["inventory"]; ok {
		t.Fatalf("unknown inventory must remain absent: %#v", fact)
	}
	if _, ok := fact["promotion"]; ok || fact["discounts"] != nil || validUntil != "" {
		t.Fatalf("expired promotion must remain absent: %#v / %q", fact, validUntil)
	}
	if factsVersion == "" || promotionVersion == "" {
		t.Fatalf("versions must be recorded: facts=%q promotion=%q", factsVersion, promotionVersion)
	}
}

func TestVerifyMerchantScopeRejectsCrossTenantOrSessionSet(t *testing.T) {
	set := map[string]any{"merchant_scope": map[string]any{
		"tenant_id": "tenant-a", "business_session_id": "session-a",
	}}
	if err := verifyMerchantScope(set, "tenant-b", "session-a"); err == nil {
		t.Fatal("cross-tenant set was accepted")
	}
	if err := verifyMerchantScope(set, "tenant-a", "session-b"); err == nil {
		t.Fatal("cross-session set was accepted")
	}
}
