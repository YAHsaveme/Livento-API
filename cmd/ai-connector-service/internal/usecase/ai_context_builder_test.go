package usecase

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type fakeAIContextRepository struct {
	productQuery domain.AIProductContextQuery
	viewerQuery  domain.AIViewerContextQuery
	products     []domain.AIProductContext
	viewer       *domain.AIViewerContext
	snapshot     *domain.AIContextSnapshot
	productErr   error
	viewerErr    error
	snapshotErr  error
}

func (r *fakeAIContextRepository) ListProductsForAIContext(_ context.Context, query domain.AIProductContextQuery) ([]domain.AIProductContext, error) {
	r.productQuery = query
	if r.productErr != nil {
		return nil, r.productErr
	}
	return r.products, nil
}

func (r *fakeAIContextRepository) GetViewerForAIContext(_ context.Context, query domain.AIViewerContextQuery) (*domain.AIViewerContext, error) {
	r.viewerQuery = query
	if r.viewerErr != nil {
		return nil, r.viewerErr
	}
	return r.viewer, nil
}

func (r *fakeAIContextRepository) CreateAIContextSnapshot(_ context.Context, snapshot *domain.AIContextSnapshot) error {
	r.snapshot = snapshot
	return r.snapshotErr
}

func TestDefaultLiveChatAIContextBuilderBuildsProductViewerSnapshot(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	productID := "f84d1b21-8a50-481c-86f4-4f11f5913e14"
	viewerID := "dd9a89ab-439f-481d-9d99-fd83bfd21482"
	repo := &fakeAIContextRepository{
		products: []domain.AIProductContext{
			{
				ID:        productID,
				SKU:       "sku-001",
				Name:      "Livento Starter Kit",
				Status:    "active",
				AISummary: "Approved product summary.",
				Claims: []domain.AIProductClaimContext{
					{ID: "claim-1", ClaimType: "feature", Text: "Approved claim"},
				},
			},
		},
		viewer: &domain.AIViewerContext{
			ID:                viewerID,
			Platform:          "tiktok",
			PlatformUserID:    "viewer-1",
			Username:          "huy",
			AIConsentStatus:   "opted_in",
			PIIClassification: "pseudonymous",
		},
	}
	builder := NewDefaultLiveChatAIContextBuilder(repo, AIContextBuilderOptions{
		MaxProducts:       3,
		ClaimsPerProduct:  2,
		ViewerSignalLimit: 4,
		SnapshotTTL:       time.Hour,
		Clock:             func() time.Time { return now },
	})

	envelope, err := builder.BuildLiveChatContext(context.Background(), eventbus.Event{
		EventID:       "evt-chat-1",
		EventType:     domain.TopicChatMessageReceived,
		CorrelationID: "trace-1",
	}, domain.NormalizedChatMessage{
		TenantID:  "tenant-1",
		SessionID: "f36551a2-2180-47bd-b7d6-cf8c58c63327",
		Platform:  "tiktok",
		UserID:    "viewer-1",
		UserName:  "huy",
		Language:  "vi",
		Message:   "Gia bao nhieu?",
		Metadata: map[string]any{
			"product_id":  "sku-001",
			"product_ids": []any{"sku-002", "sku-001"},
			"products": []any{
				map[string]any{"sku": "sku-003"},
			},
		},
	}, "req-chat-1", "idem-chat-1")
	if err != nil {
		t.Fatalf("BuildLiveChatContext() error = %v", err)
	}
	if envelope == nil {
		t.Fatal("envelope is nil")
	}
	if repo.productQuery.ClaimsInCreationOrder {
		t.Fatal("live chat context must keep the default claim ordering")
	}
	wantRefs := []string{"sku-001", "sku-002", "sku-003"}
	if !reflect.DeepEqual(repo.productQuery.ProductRefs, wantRefs) {
		t.Fatalf("product refs = %#v, want %#v", repo.productQuery.ProductRefs, wantRefs)
	}
	if repo.viewerQuery.Platform != "tiktok" || repo.viewerQuery.PlatformUserID != "viewer-1" {
		t.Fatalf("viewer query = %#v", repo.viewerQuery)
	}
	if len(envelope.Products) != 1 || envelope.Products[0].ID != productID {
		t.Fatalf("products = %#v", envelope.Products)
	}
	if envelope.Viewer == nil || envelope.Viewer.ID != viewerID {
		t.Fatalf("viewer = %#v", envelope.Viewer)
	}
	if envelope.Guardrails.MissingProductBehavior == "" {
		t.Fatal("missing product guardrail is empty")
	}
	if repo.snapshot == nil {
		t.Fatal("snapshot was not created")
	}
	if repo.snapshot.ContextHash == "" || len(repo.snapshot.ContextHash) != 64 {
		t.Fatalf("context hash = %q, want sha256 hex", repo.snapshot.ContextHash)
	}
	if len(repo.snapshot.ProductLinks) != 1 || repo.snapshot.ProductLinks[0].ProductID != productID {
		t.Fatalf("snapshot product links = %#v", repo.snapshot.ProductLinks)
	}
	if repo.snapshot.ExpiresAt == nil || !repo.snapshot.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("snapshot expires_at = %v", repo.snapshot.ExpiresAt)
	}
}

func TestDefaultLiveChatAIContextBuilderOmitsOptedOutViewer(t *testing.T) {
	repo := &fakeAIContextRepository{
		viewer: &domain.AIViewerContext{
			ID:              "viewer-profile-1",
			Platform:        "tiktok",
			PlatformUserID:  "viewer-1",
			AIConsentStatus: "opted_out",
		},
	}
	builder := NewDefaultLiveChatAIContextBuilder(repo, AIContextBuilderOptions{})

	envelope, err := builder.BuildLiveChatContext(context.Background(), eventbus.Event{}, domain.NormalizedChatMessage{
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Platform:  "tiktok",
		UserID:    "viewer-1",
		UserName:  "huy",
	}, "req-chat-1", "idem-chat-1")
	if err != nil {
		t.Fatalf("BuildLiveChatContext() error = %v", err)
	}
	if envelope.Viewer != nil {
		t.Fatalf("viewer = %#v, want nil for opted-out viewer", envelope.Viewer)
	}
	if repo.snapshot == nil || repo.snapshot.ViewerProfileID != "" {
		t.Fatalf("snapshot viewer profile id = %q, want empty", repo.snapshot.ViewerProfileID)
	}
}
