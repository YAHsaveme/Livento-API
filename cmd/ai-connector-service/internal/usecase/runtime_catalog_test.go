package usecase

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type runtimeCatalogControlStub struct {
	domain.AIRuntimeControlUsecase
	attached *domain.AIRuntimeAttachRequest
	planned  *domain.AIRuntimePlanRequest
}

func (s *runtimeCatalogControlStub) Attach(
	_ context.Context,
	_,
	_ string,
	req domain.AIRuntimeAttachRequest,
) (map[string]any, error) {
	s.attached = &req
	return map[string]any{"ok": true}, nil
}

func (s *runtimeCatalogControlStub) CreatePlan(
	_ context.Context,
	_,
	_ string,
	req domain.AIRuntimePlanRequest,
) (*domain.AIRuntimePlanResponse, error) {
	s.planned = &req
	return &domain.AIRuntimePlanResponse{
		OK:        true,
		SessionID: "runtime-1",
		Plan: domain.AIRuntimeRunPlan{
			Phases: []string{"opening", "selling", "closing"},
			Selling: []domain.AIRuntimeSellingPhase{{
				ProductID:   req.Products[0].ID,
				ProductName: req.Products[0].Name,
			}},
		},
	}, nil
}

func startP0RuntimeCatalogSession(t *testing.T, sessions *memoryRuntimeControlRepo) {
	t.Helper()
	provider := &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
		capabilities: domain.AIRuntimeCapabilities{
			Version:   executioncontract.Version,
			Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"},
		},
	}
	starter := NewAIRuntimeControlUsecase(sessions, sessions, provider, AIRuntimeControlOptions{})
	started, err := starter.StartSession(
		context.Background(), "tenant-1", "business-1", "actor-1", "start-with-contract", domain.StartAIRuntimeSessionRequest{
			ExecutionContract: executioncontract.Version,
		},
	)
	if err != nil {
		t.Fatalf("StartSession() error = %v", err)
	}
	if started.Session.Metadata["execution_contract"] != executioncontract.Version {
		t.Fatalf("started session execution contract = %#v, want %q", started.Session.Metadata, executioncontract.Version)
	}
}

func TestRuntimeCatalogAllowsAuthoritativelyLegacySession(t *testing.T) {
	repo := &fakeAIContextRepository{
		products: []domain.AIProductContext{{
			ID:                "product-1",
			ExternalProductID: "sku-1",
			Name:              "Livento product",
		}},
	}
	control := &runtimeCatalogControlStub{}
	sessionRepo := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "stream-1", CatalogPreparationMode: domain.CatalogPreparationModeLegacy,
		},
		session: &domain.AIRuntimeSession{
			TenantID: "tenant-1", StreamSessionID: "stream-1", Metadata: map[string]any{},
		},
	}
	preparer := NewDefaultRuntimeCatalogPreparer(repo, control, RuntimeCatalogPreparerOptions{
		CreateRunPlan: true,
		SessionRepo:   sessionRepo,
	})

	report, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "stream-1")
	if err != nil {
		t.Fatalf("PrepareWithReport() error = %v", err)
	}
	if report.ProductCount != 1 || report.Plan == nil {
		t.Fatalf("report = %#v, want one product and a run plan", report)
	}
	if control.attached == nil || len(control.attached.Products) != 1 {
		t.Fatalf("attached = %#v, want one approved product", control.attached)
	}
	if control.attached.Products[0].ID != "product-1" {
		t.Fatalf("attached product ID = %q, want Livento internal product ID", control.attached.Products[0].ID)
	}
	if control.planned == nil || len(control.planned.Products) != 1 {
		t.Fatalf("planned = %#v, want the same frozen catalog", control.planned)
	}
	if sessionRepo.session.Metadata["catalog_preparation"] == nil {
		t.Fatal("catalog preparation was not persisted in Livento session metadata")
	}
}

func TestRuntimeCatalogPreparesP0EventBindingFromLiventoSession(t *testing.T) {
	repo := &fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}}
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "business-1", Platform: "Facebook",
			ConnectedAccountID: "page-1", ExternalSessionID: "live-1",
			CatalogPreparationMode: domain.CatalogPreparationModeLegacy,
		},
		session: &domain.AIRuntimeSession{TenantID: "tenant-1", StreamSessionID: "business-1", Metadata: map[string]any{}},
	}
	preparer := NewDefaultRuntimeCatalogPreparer(repo, control, RuntimeCatalogPreparerOptions{SessionRepo: sessions})
	if _, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1"); err != nil {
		t.Fatal(err)
	}
	binding := control.attached.PlatformEventBinding
	if binding == nil || binding.ContractVersion != "p0.v1" || binding.TenantID != "tenant-1" ||
		binding.BusinessSessionID != "business-1" || binding.Platform != "facebook" ||
		binding.ConnectedAccountID != "page-1" || binding.ExternalSessionID != "live-1" {
		t.Fatalf("prepared binding = %#v", binding)
	}
	if repo.productQuery.ClaimsInCreationOrder {
		t.Fatal("runtime catalog must keep the default claim ordering")
	}
}

func TestRuntimeCatalogRejectsRawPreparationForP0MerchantSessionStartedWithExecutionContract(t *testing.T) {
	repo := &fakeAIContextRepository{products: []domain.AIProductContext{{
		ID: "product-1", Name: "Product",
	}}}
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "business-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
			CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
		},
	}
	startP0RuntimeCatalogSession(t, sessions)
	preparer := NewDefaultRuntimeCatalogPreparer(repo, control, RuntimeCatalogPreparerOptions{
		CreateRunPlan: true,
		SessionRepo:   sessions,
	})

	_, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("PrepareWithReport() error = %v, want P0 merchant preparation rejection", err)
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("raw catalog knowledge reached the P0 runtime: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if _, ok := sessions.session.Metadata["catalog_preparation"]; ok {
		t.Fatalf("raw catalog preparation was persisted for P0 session: %#v", sessions.session.Metadata)
	}
}

func TestRuntimeCatalogRejectsP0StartWhenExecutionContractIsOmitted(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "business-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
		CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
	}}
	provider := &p0RuntimeProvider{
		trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
		capabilities: domain.AIRuntimeCapabilities{
			Version:   executioncontract.Version,
			Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"},
		},
	}
	starter := NewAIRuntimeControlUsecase(sessions, sessions, provider, AIRuntimeControlOptions{})
	if _, err := starter.StartSession(
		context.Background(), "tenant-1", "business-1", "actor-1", "start-without-contract", domain.StartAIRuntimeSessionRequest{},
	); err != nil {
		t.Fatalf("StartSession() error = %v", err)
	}

	control := &runtimeCatalogControlStub{}
	preparer := NewDefaultRuntimeCatalogPreparer(
		&fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}},
		control,
		RuntimeCatalogPreparerOptions{CreateRunPlan: true, SessionRepo: sessions},
	)
	_, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("PrepareWithReport() error = %v, want P0 merchant preparation rejection", err)
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("raw catalog knowledge reached the P0 runtime: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if _, ok := sessions.session.Metadata["catalog_preparation"]; ok {
		t.Fatalf("raw catalog preparation was persisted for P0 session: %#v", sessions.session.Metadata)
	}
}

func TestRuntimeCatalogMerchantModeRejectsDowngradedExecutionContractMarker(t *testing.T) {
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "business-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
			CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
		},
	}
	startP0RuntimeCatalogSession(t, sessions)
	sessions.session.Metadata["execution_contract"] = "legacy"
	preparer := NewDefaultRuntimeCatalogPreparer(
		&fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}},
		control,
		RuntimeCatalogPreparerOptions{CreateRunPlan: true, SessionRepo: sessions},
	)

	_, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("PrepareWithReport() error = %v, want P0 merchant preparation rejection", err)
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("downgraded marker reached the raw catalog path: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if _, ok := sessions.session.Metadata["catalog_preparation"]; ok {
		t.Fatalf("raw catalog preparation was persisted for downgraded marker: %#v", sessions.session.Metadata)
	}
}

func TestRuntimeCatalogRejectsUnknownServerCatalogClassification(t *testing.T) {
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{TenantID: "tenant-1", StreamSessionID: "business-1"},
		session: &domain.AIRuntimeSession{
			TenantID: "tenant-1", StreamSessionID: "business-1", Metadata: map[string]any{},
		},
	}
	preparer := NewDefaultRuntimeCatalogPreparer(
		&fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}},
		control,
		RuntimeCatalogPreparerOptions{CreateRunPlan: true, SessionRepo: sessions},
	)

	_, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("PrepareWithReport() error = %v, want unknown-classification rejection", err)
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("unknown classification reached the raw catalog path: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if _, ok := sessions.session.Metadata["catalog_preparation"]; ok {
		t.Fatalf("raw catalog preparation was persisted for unknown classification: %#v", sessions.session.Metadata)
	}
}

func TestRuntimeCatalogMerchantModeRejectsRetriesWithoutMutatingState(t *testing.T) {
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "business-1", CatalogPreparationMode: domain.CatalogPreparationModeMerchantPreparationRequired,
		},
		session: &domain.AIRuntimeSession{
			TenantID: "tenant-1", StreamSessionID: "business-1", Status: domain.AIRuntimeSessionStatusActive,
			Metadata: map[string]any{"execution_contract": "legacy"},
		},
	}
	beforeMetadata := map[string]any{"execution_contract": "legacy"}
	preparer := NewDefaultRuntimeCatalogPreparer(
		&fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}},
		control,
		RuntimeCatalogPreparerOptions{CreateRunPlan: true, SessionRepo: sessions},
	)

	for attempt := 0; attempt < 2; attempt++ {
		if _, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "business-1"); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("attempt %d PrepareWithReport() error = %v, want rejection", attempt+1, err)
		}
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("retry reached the raw catalog path: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if sessions.session.Status != domain.AIRuntimeSessionStatusActive || !reflect.DeepEqual(sessions.session.Metadata, beforeMetadata) {
		t.Fatalf("rejected retries mutated runtime state: %#v", sessions.session)
	}
}

func TestRuntimeCatalogRejectsCrossTenantBindingBeforeRawPreparation(t *testing.T) {
	control := &runtimeCatalogControlStub{}
	sessions := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "business-1", CatalogPreparationMode: domain.CatalogPreparationModeLegacy,
		},
		session: &domain.AIRuntimeSession{TenantID: "tenant-1", StreamSessionID: "business-1", Metadata: map[string]any{}},
	}
	preparer := NewDefaultRuntimeCatalogPreparer(
		&fakeAIContextRepository{products: []domain.AIProductContext{{ID: "product-1", Name: "Product"}}},
		control,
		RuntimeCatalogPreparerOptions{CreateRunPlan: true, SessionRepo: sessions},
	)

	_, err := preparer.PrepareWithReport(context.Background(), "tenant-2", "business-1")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("PrepareWithReport() error = %v, want cross-tenant classification rejection", err)
	}
	if control.attached != nil || control.planned != nil {
		t.Fatalf("cross-tenant binding reached raw catalog path: attached=%#v plan=%#v", control.attached, control.planned)
	}
	if _, ok := sessions.session.Metadata["catalog_preparation"]; ok {
		t.Fatalf("cross-tenant raw catalog preparation was persisted: %#v", sessions.session.Metadata)
	}
}

func TestRuntimeCatalogPrepareWithReportPersistsEmptyApprovedCatalog(t *testing.T) {
	repo := &fakeAIContextRepository{}
	sessionRepo := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "stream-1", CatalogPreparationMode: domain.CatalogPreparationModeLegacy,
		},
		session: &domain.AIRuntimeSession{
			TenantID: "tenant-1", StreamSessionID: "stream-1", Metadata: map[string]any{},
		},
	}
	preparer := NewDefaultRuntimeCatalogPreparer(repo, &runtimeCatalogControlStub{}, RuntimeCatalogPreparerOptions{
		CreateRunPlan: true,
		SessionRepo:   sessionRepo,
	})

	report, err := preparer.PrepareWithReport(context.Background(), "tenant-1", "stream-1")
	if err != nil {
		t.Fatalf("PrepareWithReport() error = %v", err)
	}
	if report.ProductCount != 0 || report.Plan != nil {
		t.Fatalf("report = %#v, want an empty approved catalog", report)
	}
	if sessionRepo.session.Metadata["catalog_preparation"] == nil {
		t.Fatal("empty catalog preparation was not persisted")
	}
}

func TestMapRuntimeProductUsesOnlyExactVNDPriceAndApprovedContext(t *testing.T) {
	available := 0
	promotionUntil := time.Now().UTC().Add(time.Hour)
	product := domain.AIProductContext{
		ID:                "product-1",
		ExternalProductID: "sku-public-1",
		Name:              "Áo Livento",
		ShortDescription:  "Áo cotton",
		PrimaryImageURL:   "https://cdn.example.test/product-1.jpg",
		CurrentPrice: &domain.AIPriceContext{
			Amount:          "329000",
			CompareAtAmount: "490000",
			Currency:        "VND",
		},
		CurrentInventory: &domain.AIInventoryContext{AvailableQuantity: &available},
		LivePromotion:    &domain.AILivePromotionContext{PromotionText: "Giảm trong live", PromotionValidUntil: &promotionUntil},
		Variants: []domain.AIProductVariantContext{
			{OptionValues: map[string]any{"color": "Đen", "size": "M"}},
			{OptionValues: map[string]any{"color": "Trắng", "size": "L"}},
		},
		Claims: []domain.AIProductClaimContext{
			{ClaimType: "material", Text: "Cotton 100%"},
			{ClaimType: "warranty", Text: "Đổi lỗi trong 7 ngày"},
		},
	}

	got := mapRuntimeProduct(product)

	if got.ID != product.ID || got.Name != product.Name {
		t.Fatalf("identity = %q/%q, want Livento product id and product name", got.ID, got.Name)
	}
	if got.Price == nil || *got.Price != 329000 {
		t.Fatalf("price = %#v, want 329000 VND", got.Price)
	}
	if got.OriginalPrice == nil || *got.OriginalPrice != 490000 {
		t.Fatalf("original price = %#v, want 490000 VND", got.OriginalPrice)
	}
	if got.InStock == nil || *got.InStock || got.StockTotal == nil || *got.StockTotal != 0 {
		t.Fatalf("stock = in_stock:%v total:%v, want false/0", got.InStock, got.StockTotal)
	}
	if len(got.Colors) != 2 || got.Colors[0] != "Trắng" || got.Colors[1] != "Đen" {
		t.Fatalf("colors = %#v, want stable sorted values", got.Colors)
	}
	if got.Material != "Cotton 100%" || got.Warranty != "Đổi lỗi trong 7 ngày" {
		t.Fatalf("approved claims were not mapped: %#v", got)
	}
	if got.Promotion != "Giảm trong live" || got.RefImage != product.PrimaryImageURL {
		t.Fatalf("live facts = promotion:%q image:%q", got.Promotion, got.RefImage)
	}
}

func TestMapRuntimeProductOmitsCurrencyAmbiguityAndFractionalVND(t *testing.T) {
	for name, price := range map[string]domain.AIPriceContext{
		"unsupported currency": {Amount: "9", Currency: "USD"},
		"fractional VND":       {Amount: "329000.5", Currency: "VND"},
	} {
		t.Run(name, func(t *testing.T) {
			got := mapRuntimeProduct(domain.AIProductContext{
				ID:           "product-1",
				Name:         "Sản phẩm",
				CurrentPrice: &price,
			})
			if got.Price != nil {
				t.Fatalf("price = %d, want omitted to prevent an incorrect VND claim", *got.Price)
			}
		})
	}
}

func TestMapRuntimeProductPreservesUnknownInventoryAndDropsExpiredPromotion(t *testing.T) {
	expired := time.Now().UTC().Add(-time.Minute)
	got := mapRuntimeProduct(domain.AIProductContext{
		ID: "product-1", Name: "Áo Livento",
		LivePromotion: &domain.AILivePromotionContext{
			PromotionText: "Khuyến mãi đã hết hạn", PromotionValidUntil: &expired,
		},
	})
	if got.InStock != nil || got.StockTotal != nil {
		t.Fatalf("unknown inventory must be omitted, got in_stock:%v total:%v", got.InStock, got.StockTotal)
	}
	if got.Promotion != "" {
		t.Fatalf("expired promotion must not be attached, got %q", got.Promotion)
	}
}

func TestDecimalToInt64RejectsInvalidAndOverflowValues(t *testing.T) {
	values := []string{"", "1.2", "not-a-number", "9223372036854775808"}
	for _, value := range values {
		if got := decimalToInt64(&value); got != nil {
			t.Fatalf("decimalToInt64(%q) = %d, want nil", value, *got)
		}
	}
}
