package usecase

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"strings"
	"time"
)

const (
	defaultListLimit = 50
	maxListLimit     = 200
)

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC()
}

type Options struct {
	Clock      Clock
	RuleEngine RuleEvaluator
	// ChatApprovalHardExpiry is how long after its ORIGINAL comment time a
	// manually approved chat item may still be delivered to the AI.
	// TEMPORARY_IMPLEMENTATION_DEFAULT (DR-CONFIG-001): zero means
	// DefaultChatApprovalHardExpiry.
	ChatApprovalHardExpiry time.Duration
	// ChatApprovalExpiryMargin: see DefaultChatApprovalExpiryMargin (zero = default).
	ChatApprovalExpiryMargin time.Duration
}

type RuleEvaluator interface {
	Evaluate(input ruleengine.Input) ruleengine.Result
}

type queueUsecase struct {
	repo         domain.QueueRepository
	access       domain.TenantAccessRepository
	clock        Clock
	ruleEngine   RuleEvaluator
	hardExpiry   time.Duration
	expiryMargin time.Duration
}

func NewQueueUsecase(repo domain.QueueRepository, access domain.TenantAccessRepository, opts Options) domain.QueueUsecase {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.RuleEngine == nil {
		opts.RuleEngine, _ = ruleengine.NewDefaultEngine()
	}
	if opts.ChatApprovalHardExpiry <= 0 {
		opts.ChatApprovalHardExpiry = DefaultChatApprovalHardExpiry
	}
	return &queueUsecase{
		repo:         repo,
		access:       access,
		clock:        opts.Clock,
		ruleEngine:   opts.RuleEngine,
		hardExpiry:   opts.ChatApprovalHardExpiry,
		expiryMargin: opts.ChatApprovalExpiryMargin,
	}
}

func (u *queueUsecase) Create(ctx context.Context, tenantID, actorID string, req domain.CreateQueueItemRequest) (*domain.ModerationQueueItem, error) {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	if err := u.requireReadAccess(ctx, tenantID, actorID); err != nil {
		return nil, err
	}

	now := u.clock.Now()
	requestedStatus := req.Status
	item := &domain.ModerationQueueItem{
		ID:               uuid.New().String(),
		TenantID:         tenantID,
		SessionID:        strings.TrimSpace(req.SessionID),
		Platform:         strings.TrimSpace(req.Platform),
		SourceType:       req.SourceType,
		SourceID:         strings.TrimSpace(req.SourceID),
		ExternalEventID:  strings.TrimSpace(req.ExternalEventID),
		IdempotencyKey:   strings.TrimSpace(req.IdempotencyKey),
		SubjectType:      req.SubjectType,
		SubjectID:        strings.TrimSpace(req.SubjectID),
		AuthorID:         strings.TrimSpace(req.AuthorID),
		AuthorUsername:   strings.TrimSpace(req.AuthorUsername),
		ContentText:      strings.TrimSpace(req.ContentText),
		ContentLanguage:  strings.TrimSpace(req.ContentLanguage),
		Categories:       normalizeCategories(req.Categories),
		Severity:         req.Severity,
		Priority:         req.Priority,
		Status:           req.Status,
		RiskScore:        cloneFloat(req.RiskScore),
		PolicyReason:     strings.TrimSpace(req.PolicyReason),
		ReviewerID:       strings.TrimSpace(req.ReviewerID),
		DecisionMetadata: map[string]any{},
		Metadata:         cloneMetadata(req.Metadata),
		DueAt:            normalizeTimePtr(req.DueAt),
		CreatedBy:        actorID,
		UpdatedBy:        actorID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if item.Platform == "" {
		item.Platform = domain.PlatformTikTok
	}
	if item.Severity == "" {
		item.Severity = domain.SeverityMedium
	}
	if item.Priority == 0 {
		item.Priority = defaultPriority(item.Severity)
	}
	if item.Status == "" {
		item.Status = domain.StatusPending
	}
	if item.ContentHash == "" {
		item.ContentHash = contentHash(item.ContentText)
	}
	evaluation := u.evaluateItem(item)
	autoModerated := applyRuleEvaluation(item, evaluation, requestedStatus, now)
	if err := validateItem(item); err != nil {
		return nil, err
	}
	if item.Status.Terminal() && !autoModerated {
		return nil, fmt.Errorf("%w: create supports only active queue statuses", domain.ErrValidation)
	}

	event := buildEvent(item, domain.EventCreated, "", item.Status, actorID, "created", nil, now)
	if err := u.repo.Create(ctx, item, event); err != nil {
		if errors.Is(err, domain.ErrDuplicateItem) {
			existing, findErr := u.findDuplicate(ctx, item)
			if findErr == nil {
				return existing, nil
			}
		}
		return nil, err
	}
	return item, nil
}

func (u *queueUsecase) Evaluate(ctx context.Context, tenantID, actorID string, req domain.EvaluateContentRequest) (*domain.RuleEvaluationResult, error) {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	if err := u.requireReadAccess(ctx, tenantID, actorID); err != nil {
		return nil, err
	}

	req.Platform = strings.TrimSpace(req.Platform)
	if req.Platform == "" {
		req.Platform = domain.PlatformTikTok
	}
	req.ContentText = strings.TrimSpace(req.ContentText)
	req.ContentLanguage = strings.TrimSpace(req.ContentLanguage)
	if !domain.IsValidPlatform(req.Platform) {
		return nil, fmt.Errorf("%w: invalid platform %q", domain.ErrValidation, req.Platform)
	}
	if !req.SourceType.Valid() {
		return nil, fmt.Errorf("%w: invalid source_type %q", domain.ErrValidation, req.SourceType)
	}
	if !req.SubjectType.Valid() {
		return nil, fmt.Errorf("%w: invalid subject_type %q", domain.ErrValidation, req.SubjectType)
	}
	if req.ContentText == "" {
		return nil, fmt.Errorf("%w: content_text is required", domain.ErrValidation)
	}

	result := u.evaluateRules(ruleengine.Input{
		Platform:        req.Platform,
		SourceType:      req.SourceType,
		SubjectType:     req.SubjectType,
		ContentText:     req.ContentText,
		ContentLanguage: req.ContentLanguage,
		Metadata:        cloneMetadata(req.Metadata),
	})
	return result, nil
}

func (u *queueUsecase) Get(ctx context.Context, tenantID, actorID, itemID string) (*domain.ModerationQueueItem, error) {
	tenantID = strings.TrimSpace(tenantID)
	if err := u.requireReadAccess(ctx, tenantID, strings.TrimSpace(actorID)); err != nil {
		return nil, err
	}
	return u.repo.Get(ctx, tenantID, strings.TrimSpace(itemID), false)
}

func (u *queueUsecase) List(ctx context.Context, actorID string, filter domain.ListQueueItemsFilter) (*domain.ListQueueItemsResult, error) {
	filter.TenantID = strings.TrimSpace(filter.TenantID)
	if err := u.requireReadAccess(ctx, filter.TenantID, strings.TrimSpace(actorID)); err != nil {
		return nil, err
	}
	if filter.Limit <= 0 {
		filter.Limit = defaultListLimit
	}
	if filter.Limit > maxListLimit {
		filter.Limit = maxListLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	if filter.Status != "" && !filter.Status.Valid() {
		return nil, fmt.Errorf("%w: invalid status %q", domain.ErrValidation, filter.Status)
	}
	if filter.Severity != "" && !filter.Severity.Valid() {
		return nil, fmt.Errorf("%w: invalid severity %q", domain.ErrValidation, filter.Severity)
	}
	if filter.SourceType != "" && !filter.SourceType.Valid() {
		return nil, fmt.Errorf("%w: invalid source_type %q", domain.ErrValidation, filter.SourceType)
	}
	if filter.Platform != "" && !domain.IsValidPlatform(filter.Platform) {
		return nil, fmt.Errorf("%w: invalid platform %q", domain.ErrValidation, filter.Platform)
	}
	items, err := u.repo.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = make([]*domain.ModerationQueueItem, 0)
	}
	return &domain.ListQueueItemsResult{Items: items, Limit: filter.Limit, Offset: filter.Offset}, nil
}

func (u *queueUsecase) Update(ctx context.Context, tenantID, actorID, itemID string, req domain.UpdateQueueItemRequest) (*domain.ModerationQueueItem, error) {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	if err := u.requireWriteAccess(ctx, tenantID, actorID); err != nil {
		return nil, err
	}

	item, err := u.repo.Get(ctx, tenantID, strings.TrimSpace(itemID), false)
	if err != nil {
		return nil, err
	}
	if item.Status.Terminal() {
		return nil, domain.ErrTerminalStatus
	}

	now := u.clock.Now()
	fromStatus := item.Status
	eventType := domain.EventUpdated
	oldReviewer := item.ReviewerID

	if req.Categories != nil {
		item.Categories = normalizeCategories(req.Categories)
	}
	if req.Severity != nil {
		severity := *req.Severity
		item.Severity = severity
	}
	if req.Priority != nil {
		item.Priority = *req.Priority
	}
	if req.Status != nil {
		status := *req.Status
		// One publication path: a chat item is approved only through Decide, the
		// path that records delivery (or an audited non-delivery).
		if status == domain.StatusApproved && item.SourceType == domain.SourceTypeChatMessage {
			return nil, domain.ErrChatApprovalRequiresDecision
		}
		if err := validateTransition(item.Status, status); err != nil {
			return nil, err
		}
		item.Status = status
	}
	if req.RiskScore != nil {
		item.RiskScore = cloneFloat(req.RiskScore)
	}
	if req.PolicyReason != nil {
		item.PolicyReason = strings.TrimSpace(*req.PolicyReason)
	}
	if req.ReviewerID != nil {
		item.ReviewerID = strings.TrimSpace(*req.ReviewerID)
	}
	if req.DecisionReason != nil {
		item.DecisionReason = strings.TrimSpace(*req.DecisionReason)
	}
	if req.DecisionMetadata != nil {
		item.DecisionMetadata = cloneMetadata(req.DecisionMetadata)
	}
	if req.Metadata != nil {
		item.Metadata = cloneMetadata(req.Metadata)
	}
	if req.DueAt != nil {
		item.DueAt = normalizeTimePtr(req.DueAt)
	}
	if item.Status.Terminal() || item.Status == domain.StatusResolved {
		reviewedAt := now
		item.ReviewedAt = &reviewedAt
	}
	if oldReviewer != item.ReviewerID && item.ReviewerID != "" && fromStatus == item.Status {
		eventType = domain.EventAssigned
	}
	item.UpdatedBy = actorID
	item.UpdatedAt = now

	if err := validateItem(item); err != nil {
		return nil, err
	}

	event := buildEvent(item, eventType, fromStatus, item.Status, actorID, strings.TrimSpace(item.DecisionReason), updateEventMetadata(req), now)
	if err := u.repo.Update(ctx, item, event); err != nil {
		return nil, err
	}
	return item, nil
}
