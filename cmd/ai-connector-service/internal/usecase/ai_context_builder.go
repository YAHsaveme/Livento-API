package usecase

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type LiveChatAIContextBuilder interface {
	BuildLiveChatContext(
		ctx context.Context,
		event eventbus.Event,
		message domain.NormalizedChatMessage,
		requestID string,
		idempotencyKey string,
	) (*domain.AIContextEnvelope, error)
}

type AIContextBuilderOptions struct {
	MaxProducts        int
	ClaimsPerProduct   int
	VariantsPerProduct int
	ViewerSignalLimit  int
	SnapshotTTL        time.Duration
	Clock              func() time.Time
}

type DefaultLiveChatAIContextBuilder struct {
	repo domain.AIContextRepository
	opts AIContextBuilderOptions
}

func NewDefaultLiveChatAIContextBuilder(repo domain.AIContextRepository, opts AIContextBuilderOptions) *DefaultLiveChatAIContextBuilder {
	if opts.MaxProducts <= 0 {
		opts.MaxProducts = 5
	}
	if opts.ClaimsPerProduct <= 0 {
		opts.ClaimsPerProduct = 6
	}
	if opts.VariantsPerProduct <= 0 {
		opts.VariantsPerProduct = 4
	}
	if opts.ViewerSignalLimit <= 0 {
		opts.ViewerSignalLimit = 5
	}
	if opts.SnapshotTTL <= 0 {
		opts.SnapshotTTL = 30 * 24 * time.Hour
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	return &DefaultLiveChatAIContextBuilder{
		repo: repo,
		opts: opts,
	}
}

func (b *DefaultLiveChatAIContextBuilder) BuildLiveChatContext(
	ctx context.Context,
	event eventbus.Event,
	message domain.NormalizedChatMessage,
	requestID string,
	idempotencyKey string,
) (*domain.AIContextEnvelope, error) {
	if b == nil || b.repo == nil {
		return nil, nil
	}

	now := b.opts.Clock().UTC()
	productRefs := productRefsFromMessage(message)
	products, err := b.repo.ListProductsForAIContext(ctx, domain.AIProductContextQuery{
		TenantID:           message.TenantID,
		SessionID:          message.SessionID,
		ProductRefs:        productRefs,
		Limit:              b.opts.MaxProducts,
		ClaimsPerProduct:   b.opts.ClaimsPerProduct,
		VariantsPerProduct: b.opts.VariantsPerProduct,
	})
	if err != nil {
		return nil, err
	}

	viewer, err := b.repo.GetViewerForAIContext(ctx, domain.AIViewerContextQuery{
		TenantID:       message.TenantID,
		Platform:       firstNonEmpty(message.Platform, message.Source),
		PlatformUserID: message.UserID,
		Username:       message.UserName,
		LimitSignals:   b.opts.ViewerSignalLimit,
	})
	if err != nil {
		return nil, err
	}
	viewer = resolveViewerContext(viewer, message)

	envelope := &domain.AIContextEnvelope{
		Version:     domain.AIContextVersion,
		Source:      "livento_backend",
		GeneratedAt: now,
		TenantID:    message.TenantID,
		SessionID:   message.SessionID,
		RequestID:   requestID,
		Locale:      firstNonEmpty(message.Language, metadataString(message.Metadata, "locale", "viewer.locale")),
		Guardrails:  domain.DefaultAIContextGuardrails(),
		Viewer:      viewer,
		Products:    products,
	}

	hash, err := domain.HashAIContext(envelope)
	if err != nil {
		return nil, err
	}
	expiresAt := now.Add(b.opts.SnapshotTTL)
	snapshot := &domain.AIContextSnapshot{
		ID:              uuid.NewString(),
		TenantID:        message.TenantID,
		SessionID:       message.SessionID,
		RequestID:       requestID,
		IdempotencyKey:  idempotencyKey,
		SourceEventID:   event.EventID,
		ViewerProfileID: viewerProfileID(viewer),
		ContextVersion:  domain.AIContextVersion,
		Status:          "created",
		ContextPayload:  envelope,
		ContextHash:     hash,
		ProductLinks:    snapshotProductLinks(products),
		ExpiresAt:       &expiresAt,
		CreatedAt:       now,
	}
	if err := b.repo.CreateAIContextSnapshot(ctx, snapshot); err != nil {
		return nil, err
	}

	return envelope, nil
}

func resolveViewerContext(viewer *domain.AIViewerContext, message domain.NormalizedChatMessage) *domain.AIViewerContext {
	if viewer != nil {
		if strings.EqualFold(viewer.AIConsentStatus, "opted_out") {
			return nil
		}
		if viewer.PlatformUserID == "" {
			viewer.PlatformUserID = message.UserID
		}
		if viewer.Username == "" {
			viewer.Username = message.UserName
		}
		return viewer
	}
	if message.UserID == "" && message.UserName == "" {
		return nil
	}
	return &domain.AIViewerContext{
		Platform:          firstNonEmpty(message.Platform, message.Source),
		PlatformUserID:    message.UserID,
		Username:          message.UserName,
		DisplayName:       message.UserName,
		AIConsentStatus:   "unknown",
		PIIClassification: "pseudonymous",
	}
}

func productRefsFromMessage(message domain.NormalizedChatMessage) []string {
	refs := []string{}
	for _, key := range []string{
		"product_id",
		"product.id",
		"product.sku",
		"commerce.product_id",
		"commerce.sku",
		"livento.product_id",
	} {
		refs = appendAnyStringRefs(refs, metadataString(message.Metadata, key))
	}
	for _, key := range []string{
		"product_ids",
		"product.ids",
		"products",
		"commerce.product_ids",
		"livento.product_ids",
	} {
		if value, ok := metadataValue(message.Metadata, key); ok {
			refs = appendAnyRefs(refs, value)
		}
	}
	return dedupeStrings(refs)
}

func appendAnyRefs(refs []string, value any) []string {
	switch v := value.(type) {
	case string:
		return appendAnyStringRefs(refs, v)
	case []string:
		for _, item := range v {
			refs = appendAnyStringRefs(refs, item)
		}
	case []any:
		for _, item := range v {
			refs = appendAnyRefs(refs, item)
		}
	case map[string]any:
		for _, key := range []string{"id", "product_id", "sku", "external_product_id", "slug"} {
			if raw, ok := v[key]; ok {
				refs = appendAnyRefs(refs, raw)
			}
		}
	}
	return refs
}

func appendAnyStringRefs(refs []string, value string) []string {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			refs = append(refs, part)
		}
	}
	return refs
}

func dedupeStrings(values []string) []string {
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

func viewerProfileID(viewer *domain.AIViewerContext) string {
	if viewer == nil {
		return ""
	}
	return viewer.ID
}

func snapshotProductLinks(products []domain.AIProductContext) []domain.AIContextSnapshotProduct {
	links := make([]domain.AIContextSnapshotProduct, 0, len(products))
	for idx, product := range products {
		link := domain.AIContextSnapshotProduct{
			ProductID: product.ID,
			Position:  idx,
		}
		if len(product.Variants) > 0 {
			link.VariantID = product.Variants[0].ID
		}
		links = append(links, link)
	}
	return links
}
