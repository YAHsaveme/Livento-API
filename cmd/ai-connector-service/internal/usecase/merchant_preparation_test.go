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

func TestMerchantFactsClaimsByTypeAndProductInfo(t *testing.T) {
	product := domain.AIProductContext{
		ID: "p1", Name: "Áo", Brand: " Livento ", Category: "Thời trang",
		Claims: []domain.AIProductClaimContext{
			{ClaimType: "feature", Text: "Vải cotton"},
			{ClaimType: "benefit", Text: "Mát"},
			{ClaimType: "feature", Text: "Bền màu"},
			{ClaimType: "feature", Text: "Vải cotton"}, // duplicate
			{ClaimType: "", Text: "Form rộng"},         // defaults to feature
			{ClaimType: "faq", Text: "  "},             // empty dropped
		},
	}
	facts, version, _, _, err := merchantFacts([]domain.AIProductContext{product}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	entry := facts["p1"]
	byType, _ := entry["claims_by_type"].(map[string][]string)
	if got := strings.Join(byType["feature"], "|"); got != "Vải cotton|Bền màu|Form rộng" {
		t.Fatalf("feature order/dedup = %q", got)
	}
	if len(byType["benefit"]) != 1 || len(byType) != 2 {
		t.Fatalf("claims_by_type = %v", byType)
	}
	// allowed_claims keeps its flat, sorted semantics.
	allowed, _ := entry["allowed_claims"].([]string)
	if len(allowed) != 5 || allowed[0] > allowed[1] {
		t.Fatalf("allowed_claims = %v", allowed)
	}
	info, _ := entry["product_info"].(map[string]string)
	if info["brand"] != "Livento" || info["category"] != "Thời trang" || len(info) != 2 {
		t.Fatalf("product_info = %v", info)
	}
	_, version2, _, _, _ := merchantFacts([]domain.AIProductContext{product}, time.Now().UTC())
	if version == "" || version != version2 {
		t.Fatalf("facts version must be deterministic: %q vs %q", version, version2)
	}
	bare := domain.AIProductContext{ID: "p2", Name: "Mũ"}
	facts, _, _, _, _ = merchantFacts([]domain.AIProductContext{bare}, time.Now().UTC())
	if _, ok := facts["p2"]["claims_by_type"]; ok {
		t.Fatal("empty claims_by_type must be omitted")
	}
	if _, ok := facts["p2"]["product_info"]; ok {
		t.Fatal("empty product_info must be omitted")
	}
}

func TestMerchantProductInfoBrandPronunciation(t *testing.T) {
	info := merchantProductInfo(domain.AIProductContext{Brand: "Livento", BrandPronunciation: " Lai-ven-to "})
	if info["brand"] != "Livento" || info["brand_pronunciation"] != "Lai-ven-to" || len(info) != 2 {
		t.Fatalf("product_info = %v", info)
	}
	if _, ok := merchantProductInfo(domain.AIProductContext{Brand: "Livento"})["brand_pronunciation"]; ok {
		t.Fatal("brand_pronunciation must be omitted when it is not set, so existing facts versions do not move")
	}
	if info := merchantProductInfo(domain.AIProductContext{BrandPronunciation: "Lai-ven-to"}); len(info) != 0 {
		t.Fatalf("a pronunciation without a brand is dropped: %v", info)
	}
}

func TestMerchantPreparationDefaultClaimCap(t *testing.T) {
	repo := &fakeAIContextRepository{}
	m := NewMerchantPreparationManager(repo, &runtimeCatalogControlStub{}, nil, merchantAuthoringStub{}, MerchantPreparationOptions{})
	_, _ = m.Create(context.Background(), "t", "s")
	if repo.productQuery.ClaimsPerProduct != 40 {
		t.Fatalf("ClaimsPerProduct = %d, want 40", repo.productQuery.ClaimsPerProduct)
	}
	if !repo.productQuery.ClaimsInCreationOrder {
		t.Fatal("merchant preparation must request creation-ordered claims")
	}
}
