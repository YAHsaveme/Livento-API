package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"strings"
	"time"
)

func (u *queueUsecase) Decide(ctx context.Context, tenantID, actorID, itemID string, req domain.DecideQueueItemRequest) (*domain.ModerationQueueItem, error) {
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

	toStatus, err := statusForDecision(req.Action)
	if err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(req.Reason)
	if requiresReason(req.Action) && reason == "" {
		return nil, fmt.Errorf("%w: reason is required for %s", domain.ErrValidation, req.Action)
	}
	if err := validateTransition(item.Status, toStatus); err != nil {
		return nil, err
	}

	now := u.clock.Now()
	fromStatus := item.Status
	reviewerID := strings.TrimSpace(req.ReviewerID)
	if reviewerID == "" {
		reviewerID = actorID
	}
	item.Status = toStatus
	item.ReviewerID = reviewerID
	item.DecisionReason = reason
	item.DecisionMetadata = cloneMetadata(req.DecisionMetadata)
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if toStatus.Terminal() || toStatus == domain.StatusResolved {
		reviewedAt := now
		item.ReviewedAt = &reviewedAt
	}

	eventMetadata := cloneMetadata(req.DecisionMetadata)
	if eventMetadata == nil {
		eventMetadata = map[string]any{}
	}
	eventMetadata["action"] = string(req.Action)
	event := buildEvent(item, domain.EventDecision, fromStatus, toStatus, actorID, reason, eventMetadata, now)
	if toStatus == domain.StatusApproved && item.SourceType == domain.SourceTypeChatMessage {
		if err := u.approveChatItem(ctx, item, fromStatus, event, actorID, now); err != nil {
			return nil, err
		}
		return item, nil
	}
	if err := u.repo.Update(ctx, item, event); err != nil {
		return nil, err
	}
	return item, nil
}

func (u *queueUsecase) Delete(ctx context.Context, tenantID, actorID, itemID string, req domain.DeleteQueueItemRequest) error {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	if err := u.requireWriteAccess(ctx, tenantID, actorID); err != nil {
		return err
	}
	item, err := u.repo.Get(ctx, tenantID, strings.TrimSpace(itemID), false)
	if err != nil {
		return err
	}
	now := u.clock.Now()
	event := buildEvent(item, domain.EventDeleted, item.Status, domain.StatusCancelled, actorID, strings.TrimSpace(req.Reason), cloneMetadata(req.Metadata), now)
	return u.repo.SoftDelete(ctx, tenantID, item.ID, actorID, now, event)
}

func (u *queueUsecase) ListEvents(ctx context.Context, tenantID, actorID, itemID string, limit, offset int) ([]*domain.QueueEvent, error) {
	tenantID = strings.TrimSpace(tenantID)
	if err := u.requireReadAccess(ctx, tenantID, strings.TrimSpace(actorID)); err != nil {
		return nil, err
	}
	if _, err := u.repo.Get(ctx, tenantID, strings.TrimSpace(itemID), false); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	if offset < 0 {
		offset = 0
	}
	events, err := u.repo.ListEvents(ctx, tenantID, strings.TrimSpace(itemID), limit, offset)
	if err != nil {
		return nil, err
	}
	if events == nil {
		events = make([]*domain.QueueEvent, 0)
	}
	return events, nil
}

func (u *queueUsecase) requireReadAccess(ctx context.Context, tenantID, actorID string) error {
	role, err := u.role(ctx, tenantID, actorID)
	if err != nil {
		return err
	}
	switch role {
	case "owner", "admin", "content", "operator", "moderator", "viewer", "member":
		return nil
	default:
		return domain.ErrPermissionDenied
	}
}

func (u *queueUsecase) requireWriteAccess(ctx context.Context, tenantID, actorID string) error {
	role, err := u.role(ctx, tenantID, actorID)
	if err != nil {
		return err
	}
	switch role {
	case "owner", "admin", "moderator":
		return nil
	default:
		return domain.ErrPermissionDenied
	}
}

func (u *queueUsecase) role(ctx context.Context, tenantID, actorID string) (string, error) {
	if tenantID == "" {
		return "", fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if actorID == "" {
		return "", domain.ErrPermissionDenied
	}
	if u.access == nil {
		return "", domain.ErrPermissionDenied
	}
	role, err := u.access.GetRole(ctx, tenantID, actorID)
	if err != nil {
		return "", err
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return "", domain.ErrPermissionDenied
	}
	return role, nil
}

func (u *queueUsecase) findDuplicate(ctx context.Context, item *domain.ModerationQueueItem) (*domain.ModerationQueueItem, error) {
	if item.IdempotencyKey != "" {
		if existing, err := u.repo.GetByIdempotencyKey(ctx, item.TenantID, item.IdempotencyKey); err == nil {
			return existing, nil
		}
	}
	if item.SourceID != "" {
		return u.repo.GetBySource(ctx, item.TenantID, item.SourceType, item.SourceID)
	}
	return nil, domain.ErrDuplicateItem
}

func (u *queueUsecase) evaluateItem(item *domain.ModerationQueueItem) *domain.RuleEvaluationResult {
	return u.evaluateRules(ruleengine.Input{
		Platform:        item.Platform,
		SourceType:      item.SourceType,
		SubjectType:     item.SubjectType,
		ContentText:     item.ContentText,
		ContentLanguage: item.ContentLanguage,
		Metadata:        cloneMetadata(item.Metadata),
	})
}

func (u *queueUsecase) evaluateRules(input ruleengine.Input) *domain.RuleEvaluationResult {
	if u.ruleEngine == nil {
		return &domain.RuleEvaluationResult{
			Version:   ruleengine.Version,
			Action:    domain.RuleActionAllow,
			Severity:  domain.SeverityLow,
			Priority:  0,
			RiskScore: 0,
			Passed:    true,
		}
	}
	result := u.ruleEngine.Evaluate(input)
	return convertRuleResult(result)
}

func applyRuleEvaluation(item *domain.ModerationQueueItem, evaluation *domain.RuleEvaluationResult, requestedStatus domain.QueueStatus, now time.Time) bool {
	if evaluation == nil {
		return false
	}
	item.Metadata = mergeModerationMetadata(item.Metadata, evaluation)
	if evaluation.Passed {
		return false
	}

	item.Categories = mergeCategories(item.Categories, evaluation.Categories)
	if severityRank(evaluation.Severity) > severityRank(item.Severity) || item.Severity == "" {
		item.Severity = evaluation.Severity
	}
	if item.Priority < evaluation.Priority {
		item.Priority = evaluation.Priority
	}
	if item.RiskScore == nil || *item.RiskScore < evaluation.RiskScore {
		item.RiskScore = cloneFloat(&evaluation.RiskScore)
	}
	if strings.TrimSpace(item.PolicyReason) == "" {
		item.PolicyReason = evaluation.PolicyReason
	}

	applied := false
	if shouldApplyEvaluationStatus(evaluation.Status, requestedStatus, item.Status) {
		item.Status = evaluation.Status
		applied = true
	}
	if item.Status == domain.StatusBlocked {
		reviewedAt := now
		item.ReviewedAt = &reviewedAt
		if item.ReviewerID == "" {
			item.ReviewerID = "system:rule_engine"
		}
		if item.DecisionReason == "" {
			item.DecisionReason = evaluation.PolicyReason
		}
		item.DecisionMetadata = mergeMetadata(item.DecisionMetadata, map[string]any{
			"automated":     true,
			"engine":        evaluation.Version,
			"action":        string(evaluation.Action),
			"risk_score":    evaluation.RiskScore,
			"matched_rules": compactRuleMatches(evaluation.Matches),
		})
		applied = true
	}
	return applied
}

func shouldApplyEvaluationStatus(evaluationStatus, requestedStatus, currentStatus domain.QueueStatus) bool {
	if evaluationStatus == "" {
		return false
	}
	if requestedStatus != "" && requestedStatus != domain.StatusPending && severityStatusRank(requestedStatus) >= severityStatusRank(evaluationStatus) {
		return false
	}
	return severityStatusRank(evaluationStatus) > severityStatusRank(currentStatus)
}

func convertRuleResult(result ruleengine.Result) *domain.RuleEvaluationResult {
	matches := make([]domain.RuleMatch, 0, len(result.Matches))
	for _, match := range result.Matches {
		matches = append(matches, domain.RuleMatch{
			RuleID:    match.RuleID,
			RuleName:  match.RuleName,
			Action:    domain.RuleAction(match.Action),
			Category:  match.Category,
			Severity:  match.Severity,
			RiskScore: match.RiskScore,
			Priority:  match.Priority,
			MatchType: string(match.MatchType),
			Keyword:   match.Keyword,
			Excerpt:   match.Excerpt,
			Metadata:  cloneMetadata(match.Metadata),
		})
	}
	return &domain.RuleEvaluationResult{
		Version:      result.Version,
		Action:       domain.RuleAction(result.Action),
		Status:       result.Status,
		Severity:     result.Severity,
		Priority:     result.Priority,
		RiskScore:    result.RiskScore,
		Categories:   normalizeCategories(result.Categories),
		PolicyReason: result.PolicyReason,
		Matches:      matches,
		Passed:       result.Passed,
	}
}

func validateItem(item *domain.ModerationQueueItem) error {
	if strings.TrimSpace(item.TenantID) == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if !domain.IsValidPlatform(item.Platform) {
		return fmt.Errorf("%w: invalid platform %q", domain.ErrValidation, item.Platform)
	}
	if !item.SourceType.Valid() {
		return fmt.Errorf("%w: invalid source_type %q", domain.ErrValidation, item.SourceType)
	}
	if !item.SubjectType.Valid() {
		return fmt.Errorf("%w: invalid subject_type %q", domain.ErrValidation, item.SubjectType)
	}
	if strings.TrimSpace(item.ContentText) == "" && strings.TrimSpace(item.PolicyReason) == "" {
		return fmt.Errorf("%w: content_text or policy_reason is required", domain.ErrValidation)
	}
	if !item.Severity.Valid() {
		return fmt.Errorf("%w: invalid severity %q", domain.ErrValidation, item.Severity)
	}
	if !item.Status.Valid() {
		return fmt.Errorf("%w: invalid status %q", domain.ErrValidation, item.Status)
	}
	if item.Priority < 0 || item.Priority > 100 {
		return fmt.Errorf("%w: priority must be between 0 and 100", domain.ErrValidation)
	}
	if item.RiskScore != nil && (*item.RiskScore < 0 || *item.RiskScore > 1) {
		return fmt.Errorf("%w: risk_score must be between 0 and 1", domain.ErrValidation)
	}
	for _, category := range item.Categories {
		if !validCategory(category) {
			return fmt.Errorf("%w: invalid category %q", domain.ErrValidation, category)
		}
	}
	return nil
}
