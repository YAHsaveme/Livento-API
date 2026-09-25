package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// MerchantScriptAuthoringClient is deliberately narrow: it is the only
// authoring surface the tenant-scoped merchant preparation flow may use.
// Provider-wide runtime operator APIs are not part of this facade.
type MerchantScriptAuthoringClient interface {
	CreateMerchantScriptSet(context.Context, map[string]any) (map[string]any, error)
	GetMerchantScriptSet(context.Context, string) (map[string]any, error)
	SaveMerchantDraft(context.Context, string, string, map[string]any) (map[string]any, error)
	SubmitMerchantDraft(context.Context, string, string) (map[string]any, error)
	ApproveMerchantScriptSet(context.Context, string, map[string]any) (map[string]any, error)
}

type MerchantPreparationManager interface {
	Create(context.Context, string, string) (map[string]any, error)
	Get(context.Context, string, string) (map[string]any, error)
	SaveDrafts(context.Context, string, string, []MerchantDraft) (map[string]any, error)
	Submit(context.Context, string, string, []string) (map[string]any, error)
	Approve(context.Context, string, string, string, []string, map[string]string) (map[string]any, error)
	Bind(context.Context, string, string) (map[string]any, error)
}

type MerchantDraft struct {
	ProductID   string `json:"product_id"`
	DisplayText string `json:"display_text"`
	SpokenText  string `json:"spoken_text,omitempty"`
	Revision    *int   `json:"revision,omitempty"`
}

type MerchantPreparationOptions struct {
	MaxProducts        int
	ClaimsPerProduct   int
	VariantsPerProduct int
	Clock              func() time.Time
}

type merchantPreparationManager struct {
	contextRepo domain.AIContextRepository
	control     domain.AIRuntimeControlUsecase
	sessions    domain.AIRuntimeSessionRepository
	authoring   MerchantScriptAuthoringClient
	opts        MerchantPreparationOptions
}

func NewMerchantPreparationManager(
	contextRepo domain.AIContextRepository,
	control domain.AIRuntimeControlUsecase,
	sessions domain.AIRuntimeSessionRepository,
	authoring MerchantScriptAuthoringClient,
	opts MerchantPreparationOptions,
) MerchantPreparationManager {
	if opts.MaxProducts <= 0 {
		opts.MaxProducts = 20
	}
	if opts.ClaimsPerProduct <= 0 {
		opts.ClaimsPerProduct = 8
	}
	if opts.VariantsPerProduct <= 0 {
		opts.VariantsPerProduct = 20
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time {
			return time.Now().UTC()
		}
	}
	return &merchantPreparationManager{
		contextRepo: contextRepo, control: control, sessions: sessions,
		authoring: authoring, opts: opts,
	}
}

func (m *merchantPreparationManager) Create(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	if err := m.ready(); err != nil {
		return nil, err
	}
	products, err := m.products(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return nil, fmt.Errorf("%w: at least one approved product is required", domain.ErrValidation)
	}
	for _, product := range products {
		if product.CurrentPrice != nil && !isVNDCurrency(product.CurrentPrice.Currency) {
			return nil, fmt.Errorf("%w: product %s uses unsupported currency %q", domain.ErrValidation, product.ID, product.CurrentPrice.Currency)
		}
	}
	facts, factsVersion, promotionVersion, validUntil, err := merchantFacts(products, m.opts.Clock())
	if err != nil {
		return nil, err
	}
	productIDs := make([]string, 0, len(products))
	for _, product := range products {
		productIDs = append(productIDs, product.ID)
	}
	sort.Strings(productIDs)
	created, err := m.authoring.CreateMerchantScriptSet(ctx, map[string]any{
		"name":              "Livento merchant preparation " + sessionID,
		"transition_policy": "ORDER_AGNOSTIC",
		"product_ids":       productIDs,
		"brief": map[string]any{
			"title":                 "Livento merchant preparation",
			"tenant_id":             tenantID,
			"business_session_id":   sessionID,
			"fact_source":           "livento_approved_product_catalog",
			"product_facts_version": factsVersion,
			"promotion_version":     promotionVersion,
			"facts_valid_until":     validUntil,
			"product_facts":         facts,
		},
	})
	if err != nil {
		return nil, err
	}
	if err := verifyMerchantScope(created, tenantID, sessionID); err != nil {
		return nil, err
	}
	if m.sessions != nil {
		if _, err := m.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, sessionID, map[string]any{
			"merchant_preparation": map[string]any{"script_set_id": created["id"], "tenant_id": tenantID, "business_session_id": sessionID},
		}); err != nil {
			return nil, fmt.Errorf("persist merchant preparation: %w", err)
		}
	}
	return created, nil
}

func (m *merchantPreparationManager) Get(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	if err := m.ready(); err != nil {
		return nil, err
	}
	if m.sessions == nil {
		return nil, fmt.Errorf("%w: runtime session metadata unavailable", domain.ErrAIRuntimeUnavailable)
	}
	session, err := m.sessions.GetRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	preparation, ok := session.Metadata["merchant_preparation"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: merchant preparation was not created", domain.ErrAIRuntimeSessionNotFound)
	}
	scriptSetID, _ := preparation["script_set_id"].(string)
	if strings.TrimSpace(scriptSetID) == "" {
		return nil, fmt.Errorf("%w: merchant preparation script set is missing", domain.ErrAIRuntimeSessionNotFound)
	}
	set, err := m.authoring.GetMerchantScriptSet(ctx, scriptSetID)
	if err != nil {
		return nil, err
	}
	if err := verifyMerchantScope(set, tenantID, sessionID); err != nil {
		return nil, err
	}
	return set, nil
}

func (m *merchantPreparationManager) SaveDrafts(ctx context.Context, tenantID, sessionID string, drafts []MerchantDraft) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(drafts) == 0 {
		return nil, fmt.Errorf("%w: at least one draft is required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	for _, draft := range drafts {
		if _, ok := allowed[draft.ProductID]; !ok || strings.TrimSpace(draft.DisplayText) == "" {
			return nil, fmt.Errorf("%w: draft product and text must be present in this preparation", domain.ErrValidation)
		}
		if _, err := m.authoring.SaveMerchantDraft(ctx, fmt.Sprint(set["id"]), draft.ProductID, map[string]any{
			"display_text": draft.DisplayText, "spoken_text": draft.SpokenText, "revision": draft.Revision,
		}); err != nil {
			return nil, err
		}
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) Submit(ctx context.Context, tenantID, sessionID string, productIDs []string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(productIDs) == 0 {
		return nil, fmt.Errorf("%w: at least one product is required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	for _, productID := range productIDs {
		if _, ok := allowed[productID]; !ok {
			return nil, fmt.Errorf("%w: product is not in this preparation", domain.ErrValidation)
		}
		if _, err := m.authoring.SubmitMerchantDraft(ctx, fmt.Sprint(set["id"]), productID); err != nil {
			return nil, err
		}
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) Approve(ctx context.Context, tenantID, sessionID, actorID string, productIDs []string, versionIDs map[string]string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(actorID) == "" || len(productIDs) == 0 {
		return nil, fmt.Errorf("%w: authenticated human actor and products are required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	for _, productID := range productIDs {
		if _, ok := allowed[productID]; !ok || strings.TrimSpace(versionIDs[productID]) == "" {
			return nil, fmt.Errorf("%w: approval version must belong to this preparation", domain.ErrValidation)
		}
	}
	if _, err := m.authoring.ApproveMerchantScriptSet(ctx, fmt.Sprint(set["id"]), map[string]any{
		"product_ids": productIDs, "version_ids": versionIDs, "actor": actorID,
		"actor_is_human": true, "actor_authorized": true,
	}); err != nil {
		return nil, err
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) Bind(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	return m.control.BindScriptSet(ctx, tenantID, sessionID, domain.AIRuntimeScriptSetBindingRequest{
		ScriptSetID: fmt.Sprint(set["id"]), TenantID: tenantID, BusinessSessionID: sessionID,
	})
}

func (m *merchantPreparationManager) ready() error {
	if m == nil || m.contextRepo == nil || m.control == nil || m.authoring == nil {
		return fmt.Errorf("%w: merchant preparation is unavailable", domain.ErrAIRuntimeUnavailable)
	}
	return nil
}

func (m *merchantPreparationManager) products(ctx context.Context, tenantID, sessionID string) ([]domain.AIProductContext, error) {
	products, err := m.contextRepo.ListProductsForAIContext(ctx, domain.AIProductContextQuery{
		TenantID: tenantID, SessionID: sessionID, Limit: m.opts.MaxProducts,
		ClaimsPerProduct: m.opts.ClaimsPerProduct, VariantsPerProduct: m.opts.VariantsPerProduct,
	})
	if err != nil {
		return nil, fmt.Errorf("load approved Livento product context: %w", err)
	}
	return products, nil
}

func merchantFacts(products []domain.AIProductContext, now time.Time) (map[string]map[string]any, string, string, string, error) {
	facts := make(map[string]map[string]any, len(products))
	promotions := make(map[string]any)
	validUntil := time.Time{}
	for _, product := range products {
		if strings.TrimSpace(product.ID) == "" || strings.TrimSpace(product.Name) == "" {
			return nil, "", "", "", fmt.Errorf("%w: product identity and name are required", domain.ErrValidation)
		}
		entry := map[string]any{
			"product_name":   product.Name,
			"source":         "livento_approved_product_catalog",
			"source_version": stableVersion(product),
			"allowed_claims": merchantClaims(product),
		}
		if product.CurrentPrice != nil {
			if !isVNDCurrency(product.CurrentPrice.Currency) {
				return nil, "", "", "", fmt.Errorf("%w: product %s uses unsupported currency", domain.ErrValidation, product.ID)
			}
			if amount := strings.TrimSpace(product.CurrentPrice.Amount); amount != "" {
				entry["prices"] = []string{amount + " VND"}
			}
		}
		if product.CurrentInventory != nil {
			inventory := map[string]any{"source": product.CurrentInventory.Source}
			if product.CurrentInventory.AvailableQuantity != nil {
				inventory["available_quantity"] = *product.CurrentInventory.AvailableQuantity
			}
			if product.CurrentInventory.CapturedAt != nil {
				inventory["captured_at"] = product.CurrentInventory.CapturedAt.UTC().Format(time.RFC3339)
			}
			entry["inventory"] = inventory
		}
		if promotion := product.LivePromotion; promotion != nil && strings.TrimSpace(promotion.PromotionText) != "" && promotion.PromotionValidUntil != nil && promotion.PromotionValidUntil.After(now) {
			until := promotion.PromotionValidUntil.UTC()
			entry["discounts"] = []string{promotion.PromotionText}
			entry["promotion"] = map[string]any{"text": promotion.PromotionText, "valid_until": until.Format(time.RFC3339)}
			promotions[product.ID] = entry["promotion"]
			if validUntil.IsZero() || until.Before(validUntil) {
				validUntil = until
			}
		}
		facts[product.ID] = entry
	}
	return facts, "sha256:" + stableVersion(facts), "sha256:" + stableVersion(promotions), formatOptionalTime(validUntil), nil
}

func merchantClaims(product domain.AIProductContext) []string {
	claims := make([]string, 0, len(product.Claims))
	for _, claim := range product.Claims {
		if text := strings.TrimSpace(claim.Text); text != "" {
			claims = append(claims, text)
		}
	}
	if len(claims) == 0 && strings.TrimSpace(product.AISummary) != "" {
		claims = append(claims, product.AISummary)
	}
	sort.Strings(claims)
	return claims
}

func stableVersion(value any) string {
	data, _ := json.Marshal(value)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func formatOptionalTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func verifyMerchantScope(set map[string]any, tenantID, sessionID string) error {
	scope, ok := set["merchant_scope"].(map[string]any)
	if !ok || strings.TrimSpace(fmt.Sprint(scope["tenant_id"])) != tenantID || strings.TrimSpace(fmt.Sprint(scope["business_session_id"])) != sessionID {
		return fmt.Errorf("%w: script set does not belong to this tenant session", domain.ErrAIRuntimeInvalidTransition)
	}
	return nil
}

func scriptSetProducts(set map[string]any) map[string]struct{} {
	products := map[string]struct{}{}
	if raw, ok := set["product_ids"].([]any); ok {
		for _, value := range raw {
			products[fmt.Sprint(value)] = struct{}{}
		}
	}
	if raw, ok := set["product_ids"].([]string); ok {
		for _, value := range raw {
			products[value] = struct{}{}
		}
	}
	return products
}
