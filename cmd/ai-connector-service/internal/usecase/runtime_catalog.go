package usecase

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type RuntimeCatalogPreparerOptions struct {
	MaxProducts        int
	ClaimsPerProduct   int
	VariantsPerProduct int
	CreateRunPlan      bool
	SessionRepo        domain.AIRuntimeSessionRepository
}

// RuntimeCatalogPreparation is the tenant-safe result returned to Livento
// Studio after the approved Livento catalog has been frozen in the AI runtime.
// It intentionally contains no provider credentials or raw internal IDs.
type RuntimeCatalogPreparation struct {
	ProductCount int                      `json:"product_count"`
	Plan         *domain.AIRuntimeRunPlan `json:"plan,omitempty"`
}

type RuntimeCatalogManager interface {
	PrepareWithReport(ctx context.Context, tenantID, streamSessionID string) (*RuntimeCatalogPreparation, error)
}

type DefaultRuntimeCatalogPreparer struct {
	contextRepo domain.AIContextRepository
	control     domain.AIRuntimeControlUsecase
	sessions    domain.AIRuntimeSessionRepository
	opts        RuntimeCatalogPreparerOptions
}

func NewDefaultRuntimeCatalogPreparer(
	contextRepo domain.AIContextRepository,
	control domain.AIRuntimeControlUsecase,
	opts RuntimeCatalogPreparerOptions,
) *DefaultRuntimeCatalogPreparer {
	if opts.MaxProducts <= 0 {
		opts.MaxProducts = 20
	}
	if opts.ClaimsPerProduct <= 0 {
		opts.ClaimsPerProduct = 8
	}
	if opts.VariantsPerProduct <= 0 {
		opts.VariantsPerProduct = 20
	}
	return &DefaultRuntimeCatalogPreparer{
		contextRepo: contextRepo,
		control:     control,
		sessions:    opts.SessionRepo,
		opts:        opts,
	}
}

func (p *DefaultRuntimeCatalogPreparer) Prepare(ctx context.Context, tenantID, streamSessionID string) error {
	_, err := p.PrepareWithReport(ctx, tenantID, streamSessionID)
	return err
}

func (p *DefaultRuntimeCatalogPreparer) PrepareWithReport(
	ctx context.Context,
	tenantID,
	streamSessionID string,
) (*RuntimeCatalogPreparation, error) {
	if p == nil {
		return &RuntimeCatalogPreparation{}, nil
	}
	// Classify before the unconfigured no-op below, so a P0 session is never
	// reported as prepared by a partially wired preparer.
	if err := p.rejectRawCatalogForP0Session(ctx, tenantID, streamSessionID); err != nil {
		return nil, err
	}
	if p.contextRepo == nil || p.control == nil {
		return &RuntimeCatalogPreparation{}, nil
	}
	products, err := p.contextRepo.ListProductsForAIContext(ctx, domain.AIProductContextQuery{
		TenantID:           tenantID,
		SessionID:          streamSessionID,
		Limit:              p.opts.MaxProducts,
		ClaimsPerProduct:   p.opts.ClaimsPerProduct,
		VariantsPerProduct: p.opts.VariantsPerProduct,
	})
	if err != nil {
		return nil, fmt.Errorf("load approved Livento product context: %w", err)
	}
	report := &RuntimeCatalogPreparation{ProductCount: len(products)}
	if len(products) == 0 {
		return p.persistPreparation(ctx, tenantID, streamSessionID, report)
	}

	runtimeProducts := make([]domain.AIRuntimeProduct, 0, len(products))
	for _, product := range products {
		runtimeProducts = append(runtimeProducts, mapRuntimeProduct(product))
	}
	attach := domain.AIRuntimeAttachRequest{Products: runtimeProducts}
	if p.sessions != nil {
		binding, err := p.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
		if err != nil && !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
			return nil, fmt.Errorf("load platform event binding: %w", err)
		}
		if binding != nil && strings.TrimSpace(binding.Platform) != "" &&
			strings.TrimSpace(binding.ConnectedAccountID) != "" && strings.TrimSpace(binding.ExternalSessionID) != "" {
			attach.PlatformEventBinding = &domain.AIRuntimePlatformEventBinding{
				ContractVersion: "p0.v1", TenantID: tenantID,
				BusinessSessionID:  streamSessionID,
				Platform:           strings.ToLower(strings.TrimSpace(binding.Platform)),
				ConnectedAccountID: binding.ConnectedAccountID,
				ExternalSessionID:  binding.ExternalSessionID,
			}
		}
	}
	if _, err := p.control.Attach(ctx, tenantID, streamSessionID, attach); err != nil {
		return nil, fmt.Errorf("attach approved products to AI runtime: %w", err)
	}
	if p.opts.CreateRunPlan {
		created, err := p.control.CreatePlan(ctx, tenantID, streamSessionID, domain.AIRuntimePlanRequest{
			Products: runtimeProducts,
		})
		if err != nil {
			return nil, fmt.Errorf("create AI runtime run plan: %w", err)
		}
		report.Plan = &created.Plan
	}
	return p.persistPreparation(ctx, tenantID, streamSessionID, report)
}

// rejectRawCatalogForP0Session keeps raw catalog preparation available only to
// sessions positively classified as legacy by Livento's persisted stream
// session state. The classification deliberately does not inspect request or
// runtime-session metadata: callers can omit or downgrade those optional
// markers. Unknown server state fails closed before raw facts are attached,
// planned, or persisted.
func (p *DefaultRuntimeCatalogPreparer) rejectRawCatalogForP0Session(
	ctx context.Context,
	tenantID, streamSessionID string,
) error {
	if p.sessions == nil {
		return fmt.Errorf("%w: server-owned catalog preparation classification is unavailable", domain.ErrValidation)
	}
	binding, err := p.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	if err != nil {
		return fmt.Errorf("%w: load server-owned catalog preparation classification: %v", domain.ErrValidation, err)
	}
	if binding == nil {
		return fmt.Errorf("%w: server-owned catalog preparation classification is unavailable", domain.ErrValidation)
	}
	if binding.CatalogPreparationMode == domain.CatalogPreparationModeLegacy {
		return nil
	}
	if binding.CatalogPreparationMode == domain.CatalogPreparationModeMerchantPreparationRequired {
		return fmt.Errorf("%w: %w", domain.ErrValidation, domain.ErrMerchantPreparationRequired)
	}
	return fmt.Errorf("%w: server-owned catalog preparation classification is unknown", domain.ErrValidation)
}

func (p *DefaultRuntimeCatalogPreparer) persistPreparation(
	ctx context.Context,
	tenantID,
	streamSessionID string,
	report *RuntimeCatalogPreparation,
) (*RuntimeCatalogPreparation, error) {
	if p.sessions == nil {
		return report, nil
	}
	if _, err := p.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, streamSessionID, map[string]any{
		"catalog_preparation": report,
	}); err != nil {
		return nil, fmt.Errorf("persist AI runtime catalog preparation: %w", err)
	}
	return report, nil
}

func mapRuntimeProduct(product domain.AIProductContext) domain.AIRuntimeProduct {
	currentPrice := decimalToInt64(nil)
	originalPrice := decimalToInt64(nil)
	// The provider contract explicitly interprets integer prices as VND and
	// does not carry a currency field. Omitting unsupported currencies is
	// safer than letting the host announce a false VND amount.
	if product.CurrentPrice != nil && isVNDCurrency(product.CurrentPrice.Currency) {
		currentPrice = decimalToInt64(&product.CurrentPrice.Amount)
		originalPrice = decimalToInt64(&product.CurrentPrice.CompareAtAmount)
	}

	var stockTotal *int
	var inStock *bool
	if product.CurrentInventory != nil && product.CurrentInventory.AvailableQuantity != nil {
		quantity := *product.CurrentInventory.AvailableQuantity
		stockTotal = &quantity
		available := quantity > 0
		inStock = &available
	}

	features := make([]string, 0, len(product.Claims)+2)
	claimValues := make(map[string][]string)
	for _, claim := range product.Claims {
		text := strings.TrimSpace(claim.Text)
		if text == "" {
			continue
		}
		features = append(features, text)
		claimType := strings.ToLower(strings.TrimSpace(claim.ClaimType))
		claimValues[claimType] = append(claimValues[claimType], text)
	}
	if len(features) == 0 {
		if summary := strings.TrimSpace(product.AISummary); summary != "" {
			features = append(features, summary)
		}
		if notes := strings.TrimSpace(product.AISalesNotes); notes != "" {
			features = append(features, notes)
		}
	}

	colors := uniqueVariantOptions(product.Variants, "color", "colour", "màu", "mau")
	sizes := uniqueVariantOptions(product.Variants, "size", "kích thước", "kich thuoc")
	promotion := ""
	if product.LivePromotion != nil && product.LivePromotion.PromotionValidUntil != nil && product.LivePromotion.PromotionValidUntil.After(time.Now().UTC()) {
		promotion = strings.TrimSpace(product.LivePromotion.PromotionText)
	}

	return domain.AIRuntimeProduct{
		// The runtime keeps Livento's internal product identity.  External IDs
		// remain catalog metadata and must not replace the tenant-safe key.
		ID:            product.ID,
		Name:          product.Name,
		Description:   firstNonEmpty(product.ShortDescription, product.AISummary),
		Price:         currentPrice,
		OriginalPrice: originalPrice,
		Promotion:     promotion,
		Colors:        colors,
		Sizes:         sizes,
		Material:      firstClaim(claimValues, "material", "chất liệu", "chat lieu"),
		Shipping:      firstClaim(claimValues, "shipping", "delivery", "giao hàng", "giao hang"),
		Warranty:      firstClaim(claimValues, "warranty", "bảo hành", "bao hanh"),
		InStock:       inStock,
		StockTotal:    stockTotal,
		RefImage:      product.PrimaryImageURL,
		Features:      features,
	}
}

func decimalToInt64(value *string) *int64 {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil
	}
	rat := new(big.Rat)
	if _, ok := rat.SetString(strings.TrimSpace(*value)); !ok {
		return nil
	}
	// Fractional VND must not be silently truncated.
	if !rat.IsInt() || !rat.Num().IsInt64() {
		return nil
	}
	result := rat.Num().Int64()
	return &result
}

func isVNDCurrency(currency string) bool {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "VND", "VNĐ":
		return true
	default:
		return false
	}
}

func uniqueVariantOptions(variants []domain.AIProductVariantContext, keys ...string) []string {
	keySet := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		keySet[strings.ToLower(strings.TrimSpace(key))] = struct{}{}
	}
	values := make(map[string]struct{})
	for _, variant := range variants {
		for key, raw := range variant.OptionValues {
			if _, ok := keySet[strings.ToLower(strings.TrimSpace(key))]; !ok {
				continue
			}
			value := strings.TrimSpace(fmt.Sprint(raw))
			if value != "" {
				values[value] = struct{}{}
			}
		}
	}
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func firstClaim(claims map[string][]string, keys ...string) string {
	for _, key := range keys {
		values := claims[strings.ToLower(strings.TrimSpace(key))]
		if len(values) > 0 {
			return values[0]
		}
	}
	return ""
}
