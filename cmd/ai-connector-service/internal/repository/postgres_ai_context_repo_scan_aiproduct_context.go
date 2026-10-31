package repository

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"time"
)

func scanAIProductContext(row scanner) (domain.AIProductContext, productLiveOverride, error) {
	var (
		tags                []string
		variantID           *string
		livePriceAmount     *string
		liveCurrency        *string
		livePromotionText   *string
		promotionValidUntil *time.Time
	)
	product := domain.AIProductContext{}
	err := row.Scan(
		&product.ID,
		&product.ExternalProductID,
		&product.SKU,
		&product.Slug,
		&product.Name,
		&product.ShortDescription,
		&product.Brand,
		&product.BrandPronunciation,
		&product.Category,
		&tags,
		&product.Status,
		&product.Language,
		&product.PrimaryImageURL,
		&product.LandingURL,
		&product.AISummary,
		&product.AISalesNotes,
		&product.PolicyNotes,
		&variantID,
		&livePriceAmount,
		&liveCurrency,
		&livePromotionText,
		&promotionValidUntil,
	)
	if err != nil {
		return product, productLiveOverride{}, err
	}
	product.Tags = tags
	override := productLiveOverride{
		promotionValidUntil: promotionValidUntil,
	}
	setNullableString(&override.variantID, variantID)
	setNullableString(&override.livePriceAmount, livePriceAmount)
	setNullableString(&override.liveCurrency, liveCurrency)
	setNullableString(&override.livePromotionText, livePromotionText)
	return product, override, nil
}

func scanAIProductVariantContext(row scanner) (string, domain.AIProductVariantContext, error) {
	var (
		productID       string
		optionJSON      []byte
		priceAmount     *string
		compareAtAmount *string
		currency        string
		inventoryQty    *int
		inventoryPolicy string
	)
	variant := domain.AIProductVariantContext{}
	err := row.Scan(
		&productID,
		&variant.ID,
		&variant.ExternalVariantID,
		&variant.SKU,
		&variant.Name,
		&optionJSON,
		&variant.Status,
		&priceAmount,
		&compareAtAmount,
		&currency,
		&inventoryQty,
		&inventoryPolicy,
	)
	if err != nil {
		return "", variant, err
	}
	if len(optionJSON) > 0 {
		if err := json.Unmarshal(optionJSON, &variant.OptionValues); err != nil {
			return "", variant, err
		}
	}
	if priceAmount != nil {
		variant.Price = &domain.AIPriceContext{
			Amount:          *priceAmount,
			CompareAtAmount: stringFromPtr(compareAtAmount),
			Currency:        currency,
			Source:          "catalog_variant",
		}
	}
	if inventoryQty != nil {
		variant.Inventory = &domain.AIInventoryContext{
			AvailableQuantity: inventoryQty,
			InventoryPolicy:   inventoryPolicy,
			Source:            "catalog_variant",
		}
	}
	return productID, variant, nil
}

func applyLiveOverride(product *domain.AIProductContext, override productLiveOverride) {
	if product == nil {
		return
	}
	if override.livePriceAmount != "" {
		currency := strings.TrimSpace(override.liveCurrency)
		if currency == "" {
			currency = "VND"
		}
		product.CurrentPrice = &domain.AIPriceContext{
			Amount:   override.livePriceAmount,
			Currency: currency,
			Source:   "stream_live_override",
		}
	}
	if override.livePriceAmount != "" || override.livePromotionText != "" || override.promotionValidUntil != nil {
		product.LivePromotion = &domain.AILivePromotionContext{
			PriceAmount:         override.livePriceAmount,
			Currency:            override.liveCurrency,
			PromotionText:       override.livePromotionText,
			PromotionValidUntil: override.promotionValidUntil,
		}
	}
	if override.variantID == "" {
		return
	}
	for _, variant := range product.Variants {
		if variant.ID == override.variantID {
			if product.CurrentPrice == nil && variant.Price != nil {
				product.CurrentPrice = variant.Price
			}
			if product.CurrentInventory == nil && variant.Inventory != nil {
				product.CurrentInventory = variant.Inventory
			}
			return
		}
	}
}

func applyPrimaryVariantFacts(product *domain.AIProductContext) {
	if product == nil {
		return
	}
	for _, variant := range product.Variants {
		if product.CurrentPrice == nil && variant.Price != nil {
			product.CurrentPrice = variant.Price
		}
		if product.CurrentInventory == nil && variant.Inventory != nil {
			product.CurrentInventory = variant.Inventory
		}
		if product.CurrentPrice != nil && product.CurrentInventory != nil {
			return
		}
	}
}

func normalizeRefs(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func clampLimit(value, fallback, maxValue int) int {
	if value <= 0 {
		value = fallback
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

func validUUID(value string) bool {
	_, err := uuid.Parse(strings.TrimSpace(value))
	return err == nil
}

func nullableUUIDString(value string) *string {
	value = strings.TrimSpace(value)
	if !validUUID(value) {
		return nil
	}
	return &value
}

func stringFromPtr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
