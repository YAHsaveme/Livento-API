package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/usecase"
)

func TestQueueUsecaseCreateDefaultsAndNormalizes(t *testing.T) {
	now := time.Date(2026, 6, 27, 10, 0, 0, 0, time.UTC)
	repo := newFakeQueueRepo()
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: now}})

	item, err := uc.Create(context.Background(), tenantID, memberID, domain.CreateQueueItemRequest{
		SourceType:  domain.SourceTypeChatMessage,
		SourceID:    "comment-1",
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Buy this now!!!",
		Categories:  []string{"Spam", "spam", "platform policy"},
		Severity:    domain.SeverityHigh,
	})
	if err != nil {
		t.Fatalf("Create returned error: %v", err)
	}

	if item.Platform != domain.PlatformTikTok {
		t.Fatalf("Platform = %q, want %q", item.Platform, domain.PlatformTikTok)
	}
	if item.Status != domain.StatusPending {
		t.Fatalf("Status = %q, want %q", item.Status, domain.StatusPending)
	}
	if item.Priority != 80 {
		t.Fatalf("Priority = %d, want 80", item.Priority)
	}
	if len(item.Categories) != 2 || item.Categories[0] != "platform_policy" || item.Categories[1] != "spam" {
		t.Fatalf("Categories = %#v, want normalized unique categories", item.Categories)
	}
	if len(item.ContentHash) != 64 {
		t.Fatalf("ContentHash length = %d, want 64", len(item.ContentHash))
	}
	if repo.lastEvent == nil || repo.lastEvent.EventType != domain.EventCreated {
		t.Fatalf("last event = %#v, want created event", repo.lastEvent)
	}
}

func TestQueueUsecaseCreateReturnsExistingDuplicate(t *testing.T) {
	repo := newFakeQueueRepo()
	existing := &domain.ModerationQueueItem{
		ID:          itemID,
		TenantID:    tenantID,
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SourceID:    "comment-1",
		SubjectType: domain.SubjectTypeComment,
		ContentText: "already queued",
		ContentHash: "hash",
		Severity:    domain.SeverityMedium,
		Priority:    50,
		Status:      domain.StatusPending,
	}
	repo.bySource[tenantID+"|chat_message|comment-1"] = existing
	repo.duplicateOnCreate = true
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})

	item, err := uc.Create(context.Background(), tenantID, memberID, domain.CreateQueueItemRequest{
		SourceType:  domain.SourceTypeChatMessage,
		SourceID:    "comment-1",
		SubjectType: domain.SubjectTypeComment,
		ContentText: "already queued",
	})
	if err != nil {
		t.Fatalf("Create duplicate returned error: %v", err)
	}
	if item.ID != existing.ID {
		t.Fatalf("duplicate ID = %s, want existing %s", item.ID, existing.ID)
	}
}

func TestQueueUsecaseCreateAutoBlocksKeywordMatch(t *testing.T) {
	now := time.Date(2026, 6, 27, 10, 0, 0, 0, time.UTC)
	repo := newFakeQueueRepo()
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: now}})

	item, err := uc.Create(context.Background(), tenantID, memberID, domain.CreateQueueItemRequest{
		SourceType:  domain.SourceTypeChatMessage,
		SourceID:    "comment-risky-payment",
		SubjectType: domain.SubjectTypeComment,
		ContentText: "Inbox de chuyen khoan rieng qua momo rieng nha",
	})
	if err != nil {
		t.Fatalf("Create returned error: %v", err)
	}

	if item.Status != domain.StatusBlocked {
		t.Fatalf("Status = %q, want blocked", item.Status)
	}
	if item.ReviewedAt == nil || !item.ReviewedAt.Equal(now) {
		t.Fatalf("ReviewedAt = %v, want %v", item.ReviewedAt, now)
	}
	if item.RiskScore == nil || *item.RiskScore < 0.85 {
		t.Fatalf("RiskScore = %v, want >= 0.85", item.RiskScore)
	}
	if item.PolicyReason == "" {
		t.Fatal("PolicyReason is empty, want rule reason")
	}
	if item.Metadata["moderation"] == nil || item.Metadata["rule_engine"] == nil {
		t.Fatalf("Metadata = %#v, want moderation and rule_engine metadata", item.Metadata)
	}
	if repo.lastEvent == nil || repo.lastEvent.EventType != domain.EventCreated || repo.lastEvent.ToStatus != domain.StatusBlocked {
		t.Fatalf("last event = %#v, want created event to blocked", repo.lastEvent)
	}
}

func TestQueueUsecaseCreateAutoEscalatesPrivacyLeak(t *testing.T) {
	repo := newFakeQueueRepo()
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})

	item, err := uc.Create(context.Background(), tenantID, memberID, domain.CreateQueueItemRequest{
		SourceType:  domain.SourceTypeChatMessage,
		SourceID:    "comment-phone",
		SubjectType: domain.SubjectTypeComment,
		ContentText: "So cua minh la 0987654321, goi minh nhe",
	})
	if err != nil {
		t.Fatalf("Create returned error: %v", err)
	}

	if item.Status != domain.StatusEscalated {
		t.Fatalf("Status = %q, want escalated", item.Status)
	}
	if item.ReviewedAt != nil {
		t.Fatalf("ReviewedAt = %v, want nil for escalation", item.ReviewedAt)
	}
	moderation, ok := item.Metadata["moderation"].(map[string]any)
	if !ok {
		t.Fatalf("moderation metadata = %#v, want object", item.Metadata["moderation"])
	}
	if moderation["status"] != string(domain.StatusEscalated) || moderation["escalated"] != true {
		t.Fatalf("moderation metadata = %#v, want escalated status", moderation)
	}
}

func TestQueueUsecaseCreateAutoEscalatesUnsupportedAIProductFact(t *testing.T) {
	repo := newFakeQueueRepo()
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})

	item, err := uc.Create(context.Background(), tenantID, memberID, domain.CreateQueueItemRequest{
		SourceType:  domain.SourceTypeAIOutput,
		SourceID:    "reply-price-claim",
		SubjectType: domain.SubjectTypeReply,
		ContentText: "San pham con hang, gia chi 99k va giam gia 50% hom nay.",
	})
	if err != nil {
		t.Fatalf("Create returned error: %v", err)
	}

	if item.Status != domain.StatusEscalated {
		t.Fatalf("Status = %q, want escalated", item.Status)
	}
	if !containsString(item.Categories, "hallucination_risk") {
		t.Fatalf("Categories = %#v, want hallucination_risk", item.Categories)
	}
	if item.RiskScore == nil || *item.RiskScore < 0.75 {
		t.Fatalf("RiskScore = %v, want high hallucination risk", item.RiskScore)
	}
	moderation, ok := item.Metadata["moderation"].(map[string]any)
	if !ok {
		t.Fatalf("moderation metadata = %#v, want object", item.Metadata["moderation"])
	}
	if moderation["status"] != string(domain.StatusEscalated) || moderation["policy_reason"] == "" {
		t.Fatalf("moderation metadata = %#v, want escalated with policy reason", moderation)
	}
}

func TestQueueUsecaseEvaluateRequiresAccessAndReturnsDecision(t *testing.T) {
	uc := usecase.NewQueueUsecase(newFakeQueueRepo(), fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})

	result, err := uc.Evaluate(context.Background(), tenantID, memberID, domain.EvaluateContentRequest{
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeAIOutput,
		SubjectType: domain.SubjectTypeProductClaim,
		ContentText: "San pham nay cam ket khoi 100 phan tram",
	})
	if err != nil {
		t.Fatalf("Evaluate returned error: %v", err)
	}
	if result.Action != domain.RuleActionEscalate {
		t.Fatalf("Action = %q, want escalate", result.Action)
	}
	if result.Status != domain.StatusEscalated {
		t.Fatalf("Status = %q, want escalated", result.Status)
	}
	if len(result.Matches) == 0 {
		t.Fatal("Matches is empty, want evidence")
	}
}

func TestQueueUsecaseListNormalizesNilItems(t *testing.T) {
	repo := newFakeQueueRepo()
	repo.returnNilList = true
	uc := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{})

	result, err := uc.List(context.Background(), memberID, domain.ListQueueItemsFilter{TenantID: tenantID})
	if err != nil {
		t.Fatalf("List returned error: %v", err)
	}
	if result.Items == nil {
		t.Fatal("Items is nil, want an empty JSON-compatible collection")
	}
	if len(result.Items) != 0 {
		t.Fatalf("Items length = %d, want 0", len(result.Items))
	}
}

func TestQueueUsecaseDecisionRequiresAdminAndReasonForBlock(t *testing.T) {
	repo := newFakeQueueRepo()
	repo.items[itemID] = &domain.ModerationQueueItem{
		ID:          itemID,
		TenantID:    tenantID,
		Platform:    domain.PlatformTikTok,
		SourceType:  domain.SourceTypeChatMessage,
		SubjectType: domain.SubjectTypeComment,
		ContentText: "unsafe comment",
		ContentHash: "hash",
		Severity:    domain.SeverityHigh,
		Priority:    80,
		Status:      domain.StatusInReview,
	}

	memberUC := usecase.NewQueueUsecase(repo, fakeAccess{role: "member"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})
	_, err := memberUC.Decide(context.Background(), tenantID, memberID, itemID, domain.DecideQueueItemRequest{Action: domain.DecisionApprove})
	if !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("member Decide error = %v, want permission denied", err)
	}

	adminUC := usecase.NewQueueUsecase(repo, fakeAccess{role: "admin"}, usecase.Options{Clock: fixedClock{now: time.Now().UTC()}})
	_, err = adminUC.Decide(context.Background(), tenantID, adminID, itemID, domain.DecideQueueItemRequest{Action: domain.DecisionBlock})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("block without reason error = %v, want validation", err)
	}

	item, err := adminUC.Decide(context.Background(), tenantID, adminID, itemID, domain.DecideQueueItemRequest{
		Action:           domain.DecisionBlock,
		Reason:           "platform policy violation",
		DecisionMetadata: map[string]any{"rule": "tiktok_platform_policy"},
	})
	if err != nil {
		t.Fatalf("admin Decide returned error: %v", err)
	}
	if item.Status != domain.StatusBlocked {
		t.Fatalf("Status = %q, want blocked", item.Status)
	}
	if item.ReviewedAt == nil {
		t.Fatal("ReviewedAt is nil, want decision timestamp")
	}
	if repo.lastEvent == nil || repo.lastEvent.EventType != domain.EventDecision || repo.lastEvent.ToStatus != domain.StatusBlocked {
		t.Fatalf("last event = %#v, want decision to blocked", repo.lastEvent)
	}
}

const (
	tenantID = "11111111-1111-1111-1111-111111111111"
	memberID = "22222222-2222-2222-2222-222222222222"
	adminID  = "33333333-3333-3333-3333-333333333333"
	itemID   = "44444444-4444-4444-4444-444444444444"
)

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time {
	return c.now
}

type fakeAccess struct {
	role string
	err  error
}

func (a fakeAccess) GetRole(context.Context, string, string) (string, error) {
	if a.err != nil {
		return "", a.err
	}
	return a.role, nil
}

type fakeQueueRepo struct {
	items             map[string]*domain.ModerationQueueItem
	bySource          map[string]*domain.ModerationQueueItem
	byIdempotency     map[string]*domain.ModerationQueueItem
	duplicateOnCreate bool
	returnNilList     bool
	lastEvent         *domain.QueueEvent
}

func newFakeQueueRepo() *fakeQueueRepo {
	return &fakeQueueRepo{
		items:         map[string]*domain.ModerationQueueItem{},
		bySource:      map[string]*domain.ModerationQueueItem{},
		byIdempotency: map[string]*domain.ModerationQueueItem{},
	}
}

func (r *fakeQueueRepo) Create(_ context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	if r.duplicateOnCreate {
		return domain.ErrDuplicateItem
	}
	r.items[item.ID] = item
	if item.SourceID != "" {
		r.bySource[item.TenantID+"|"+string(item.SourceType)+"|"+item.SourceID] = item
	}
	if item.IdempotencyKey != "" {
		r.byIdempotency[item.TenantID+"|"+item.IdempotencyKey] = item
	}
	r.lastEvent = event
	return nil
}

func (r *fakeQueueRepo) Get(_ context.Context, tenantID, itemID string, _ bool) (*domain.ModerationQueueItem, error) {
	item := r.items[itemID]
	if item == nil || item.TenantID != tenantID {
		return nil, domain.ErrQueueItemNotFound
	}
	cloned := *item
	return &cloned, nil
}

func (r *fakeQueueRepo) GetByIdempotencyKey(_ context.Context, tenantID, idempotencyKey string) (*domain.ModerationQueueItem, error) {
	item := r.byIdempotency[tenantID+"|"+idempotencyKey]
	if item == nil {
		return nil, domain.ErrQueueItemNotFound
	}
	return item, nil
}

func (r *fakeQueueRepo) GetBySource(_ context.Context, tenantID string, sourceType domain.QueueSourceType, sourceID string) (*domain.ModerationQueueItem, error) {
	item := r.bySource[tenantID+"|"+string(sourceType)+"|"+sourceID]
	if item == nil {
		return nil, domain.ErrQueueItemNotFound
	}
	return item, nil
}

func (r *fakeQueueRepo) List(context.Context, domain.ListQueueItemsFilter) ([]*domain.ModerationQueueItem, error) {
	if r.returnNilList {
		return nil, nil
	}
	items := make([]*domain.ModerationQueueItem, 0, len(r.items))
	for _, item := range r.items {
		items = append(items, item)
	}
	return items, nil
}

func (r *fakeQueueRepo) Update(_ context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	r.items[item.ID] = item
	r.lastEvent = event
	return nil
}

func (r *fakeQueueRepo) SoftDelete(_ context.Context, tenantID, itemID, actorID string, now time.Time, event *domain.QueueEvent) error {
	item := r.items[itemID]
	if item == nil || item.TenantID != tenantID {
		return domain.ErrQueueItemNotFound
	}
	item.Status = domain.StatusCancelled
	item.DeletedBy = actorID
	item.DeletedAt = &now
	r.lastEvent = event
	return nil
}

func (r *fakeQueueRepo) ListEvents(context.Context, string, string, int, int) ([]*domain.QueueEvent, error) {
	if r.lastEvent == nil {
		return nil, nil
	}
	return []*domain.QueueEvent{r.lastEvent}, nil
}
