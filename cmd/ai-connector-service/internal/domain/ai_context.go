package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

const AIContextVersion = 1

type AIContextEnvelope struct {
	Version     int                 `json:"version"`
	Source      string              `json:"source"`
	GeneratedAt time.Time           `json:"generated_at"`
	TenantID    string              `json:"tenant_id"`
	SessionID   string              `json:"session_id,omitempty"`
	RequestID   string              `json:"request_id,omitempty"`
	Locale      string              `json:"locale,omitempty"`
	Guardrails  AIContextGuardrails `json:"guardrails"`
	Viewer      *AIViewerContext    `json:"viewer,omitempty"`
	Products    []AIProductContext  `json:"products,omitempty"`
}

type AIContextGuardrails struct {
	AuthoritativeSource       string   `json:"authoritative_source"`
	MissingProductBehavior    string   `json:"missing_product_behavior"`
	MissingViewerBehavior     string   `json:"missing_viewer_behavior"`
	AllowedProductClaimStatus []string `json:"allowed_product_claim_status"`
	SensitiveFieldsExcluded   []string `json:"sensitive_fields_excluded"`
}

type AIProductContext struct {
	ID                 string                    `json:"id"`
	ExternalProductID  string                    `json:"external_product_id,omitempty"`
	SKU                string                    `json:"sku,omitempty"`
	Slug               string                    `json:"slug,omitempty"`
	Name               string                    `json:"name"`
	ShortDescription   string                    `json:"short_description,omitempty"`
	Brand              string                    `json:"brand,omitempty"`
	BrandPronunciation string                    `json:"brand_pronunciation,omitempty"`
	Category           string                    `json:"category,omitempty"`
	Tags               []string                  `json:"tags,omitempty"`
	Status             string                    `json:"status"`
	Language           string                    `json:"language,omitempty"`
	PrimaryImageURL    string                    `json:"primary_image_url,omitempty"`
	LandingURL         string                    `json:"landing_url,omitempty"`
	AISummary          string                    `json:"ai_summary,omitempty"`
	AISalesNotes       string                    `json:"ai_sales_notes,omitempty"`
	PolicyNotes        string                    `json:"policy_notes,omitempty"`
	CurrentPrice       *AIPriceContext           `json:"current_price,omitempty"`
	CurrentInventory   *AIInventoryContext       `json:"current_inventory,omitempty"`
	LivePromotion      *AILivePromotionContext   `json:"live_promotion,omitempty"`
	Variants           []AIProductVariantContext `json:"variants,omitempty"`
	Claims             []AIProductClaimContext   `json:"claims,omitempty"`
}

type AIProductVariantContext struct {
	ID                string              `json:"id"`
	ExternalVariantID string              `json:"external_variant_id,omitempty"`
	SKU               string              `json:"sku,omitempty"`
	Name              string              `json:"name,omitempty"`
	OptionValues      map[string]any      `json:"option_values,omitempty"`
	Status            string              `json:"status"`
	Price             *AIPriceContext     `json:"price,omitempty"`
	Inventory         *AIInventoryContext `json:"inventory,omitempty"`
}

type AIPriceContext struct {
	Amount          string `json:"amount"`
	CompareAtAmount string `json:"compare_at_amount,omitempty"`
	Currency        string `json:"currency"`
	Source          string `json:"source"`
}

type AIInventoryContext struct {
	AvailableQuantity *int       `json:"available_quantity,omitempty"`
	ReservedQuantity  *int       `json:"reserved_quantity,omitempty"`
	LowStockThreshold *int       `json:"low_stock_threshold,omitempty"`
	InventoryPolicy   string     `json:"inventory_policy,omitempty"`
	CapturedAt        *time.Time `json:"captured_at,omitempty"`
	Source            string     `json:"source"`
}

type AILivePromotionContext struct {
	PriceAmount         string     `json:"price_amount,omitempty"`
	Currency            string     `json:"currency,omitempty"`
	PromotionText       string     `json:"promotion_text,omitempty"`
	PromotionValidUntil *time.Time `json:"promotion_valid_until,omitempty"`
}

type AIProductClaimContext struct {
	ID        string `json:"id"`
	ClaimType string `json:"claim_type"`
	Text      string `json:"text"`
	Locale    string `json:"locale,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
}

type AIViewerContext struct {
	ID                string                         `json:"id,omitempty"`
	Platform          string                         `json:"platform,omitempty"`
	PlatformUserID    string                         `json:"platform_user_id,omitempty"`
	Username          string                         `json:"username,omitempty"`
	DisplayName       string                         `json:"display_name,omitempty"`
	Locale            string                         `json:"locale,omitempty"`
	Timezone          string                         `json:"timezone,omitempty"`
	EngagementScore   string                         `json:"engagement_score,omitempty"`
	LoyaltyTier       string                         `json:"loyalty_tier,omitempty"`
	IsVIP             bool                           `json:"is_vip,omitempty"`
	IsModerator       bool                           `json:"is_moderator,omitempty"`
	AIConsentStatus   string                         `json:"ai_consent_status,omitempty"`
	PIIClassification string                         `json:"pii_classification,omitempty"`
	LastSeenAt        *time.Time                     `json:"last_seen_at,omitempty"`
	RecentSignals     []AIViewerProductSignalContext `json:"recent_signals,omitempty"`
}

type AIViewerProductSignalContext struct {
	SignalType     string    `json:"signal_type"`
	SignalStrength int       `json:"signal_strength"`
	ProductID      string    `json:"product_id,omitempty"`
	ProductSKU     string    `json:"product_sku,omitempty"`
	ProductName    string    `json:"product_name,omitempty"`
	OccurredAt     time.Time `json:"occurred_at"`
}

type AIProductContextQuery struct {
	TenantID         string
	SessionID        string
	ProductRefs      []string
	Limit            int
	ClaimsPerProduct int
	// ClaimsInCreationOrder selects/returns claims oldest-first instead of the
	// default most-recently-updated-first.
	ClaimsInCreationOrder bool
	VariantsPerProduct    int
}

type AIViewerContextQuery struct {
	TenantID       string
	Platform       string
	PlatformUserID string
	Username       string
	LimitSignals   int
}

type AIContextSnapshot struct {
	ID              string
	TenantID        string
	SessionID       string
	RequestID       string
	IdempotencyKey  string
	SourceEventID   string
	ViewerProfileID string
	ContextVersion  int
	Status          string
	ContextPayload  *AIContextEnvelope
	ContextHash     string
	ProductLinks    []AIContextSnapshotProduct
	ExpiresAt       *time.Time
	CreatedAt       time.Time
}

type AIContextSnapshotProduct struct {
	ProductID string
	VariantID string
	Position  int
}

type AIContextRepository interface {
	ListProductsForAIContext(ctx context.Context, query AIProductContextQuery) ([]AIProductContext, error)
	GetViewerForAIContext(ctx context.Context, query AIViewerContextQuery) (*AIViewerContext, error)
	CreateAIContextSnapshot(ctx context.Context, snapshot *AIContextSnapshot) error
}

func DefaultAIContextGuardrails() AIContextGuardrails {
	return AIContextGuardrails{
		AuthoritativeSource:    "livento_backend_product_catalog",
		MissingProductBehavior: "do_not_claim_price_stock_promotion_or_policy_when_missing",
		MissingViewerBehavior:  "treat_viewer_as_anonymous_and_do_not_infer_private_attributes",
		AllowedProductClaimStatus: []string{
			"approved",
		},
		SensitiveFieldsExcluded: []string{
			"access_token",
			"refresh_token",
			"email",
			"phone",
			"address",
			"payment_method",
			"platform_credentials",
		},
	}
}

func HashAIContext(contextPayload *AIContextEnvelope) (string, error) {
	body, err := json.Marshal(contextPayload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
