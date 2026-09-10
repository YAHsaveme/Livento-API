package usecase

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"sort"
	"strings"
	"time"
)

func validateTransition(from, to domain.QueueStatus) error {
	if to == "" || !to.Valid() {
		return fmt.Errorf("%w: invalid status %q", domain.ErrValidation, to)
	}
	if from == to {
		return nil
	}
	if from.Terminal() {
		return domain.ErrTerminalStatus
	}
	switch from {
	case domain.StatusPending:
		switch to {
		case domain.StatusInReview, domain.StatusEscalated, domain.StatusApproved, domain.StatusRejected, domain.StatusBlocked, domain.StatusCancelled:
			return nil
		}
	case domain.StatusInReview:
		switch to {
		case domain.StatusPending, domain.StatusEscalated, domain.StatusApproved, domain.StatusRejected, domain.StatusBlocked, domain.StatusResolved, domain.StatusCancelled:
			return nil
		}
	case domain.StatusEscalated:
		switch to {
		case domain.StatusInReview, domain.StatusApproved, domain.StatusRejected, domain.StatusBlocked, domain.StatusResolved, domain.StatusCancelled:
			return nil
		}
	}
	return fmt.Errorf("%w: invalid moderation status transition %s -> %s", domain.ErrValidation, from, to)
}

func statusForDecision(action domain.DecisionAction) (domain.QueueStatus, error) {
	switch action {
	case domain.DecisionApprove:
		return domain.StatusApproved, nil
	case domain.DecisionReject:
		return domain.StatusRejected, nil
	case domain.DecisionBlock:
		return domain.StatusBlocked, nil
	case domain.DecisionEscalate:
		return domain.StatusEscalated, nil
	case domain.DecisionResolve:
		return domain.StatusResolved, nil
	case domain.DecisionCancel:
		return domain.StatusCancelled, nil
	default:
		return "", fmt.Errorf("%w: invalid decision action %q", domain.ErrValidation, action)
	}
}

func requiresReason(action domain.DecisionAction) bool {
	switch action {
	case domain.DecisionReject, domain.DecisionBlock, domain.DecisionEscalate, domain.DecisionCancel:
		return true
	default:
		return false
	}
}

func buildEvent(item *domain.ModerationQueueItem, eventType domain.QueueEventType, from, to domain.QueueStatus, actorID, reason string, metadata map[string]any, now time.Time) *domain.QueueEvent {
	return &domain.QueueEvent{
		ID:         uuid.New().String(),
		TenantID:   item.TenantID,
		ItemID:     item.ID,
		EventType:  eventType,
		FromStatus: from,
		ToStatus:   to,
		ActorID:    strings.TrimSpace(actorID),
		Reason:     strings.TrimSpace(reason),
		Metadata:   cloneMetadata(metadata),
		OccurredAt: now,
	}
}

func updateEventMetadata(req domain.UpdateQueueItemRequest) map[string]any {
	metadata := map[string]any{}
	if req.Status != nil {
		metadata["status_updated"] = true
	}
	if req.ReviewerID != nil {
		metadata["reviewer_updated"] = true
	}
	if req.RiskScore != nil {
		metadata["risk_score_updated"] = true
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func mergeModerationMetadata(metadata map[string]any, evaluation *domain.RuleEvaluationResult) map[string]any {
	if evaluation == nil {
		return cloneMetadata(metadata)
	}
	merged := cloneMetadata(metadata)
	if merged == nil {
		merged = map[string]any{}
	}
	status := string(evaluation.Status)
	if status == "" && evaluation.Passed {
		status = "allowed"
	}
	moderation := map[string]any{
		"engine":        evaluation.Version,
		"action":        string(evaluation.Action),
		"status":        status,
		"blocked":       evaluation.Action == domain.RuleActionBlock,
		"escalated":     evaluation.Action == domain.RuleActionEscalate,
		"passed":        evaluation.Passed,
		"risk_score":    evaluation.RiskScore,
		"categories":    append([]string(nil), evaluation.Categories...),
		"policy_reason": evaluation.PolicyReason,
	}
	merged["moderation"] = moderation
	merged["rule_engine"] = map[string]any{
		"version":       evaluation.Version,
		"action":        string(evaluation.Action),
		"status":        status,
		"risk_score":    evaluation.RiskScore,
		"match_count":   len(evaluation.Matches),
		"matched_rules": compactRuleMatches(evaluation.Matches),
	}
	return merged
}

func compactRuleMatches(matches []domain.RuleMatch) []map[string]any {
	if len(matches) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(matches))
	for _, match := range matches {
		out = append(out, map[string]any{
			"rule_id":    match.RuleID,
			"action":     string(match.Action),
			"category":   match.Category,
			"severity":   string(match.Severity),
			"risk_score": match.RiskScore,
			"keyword":    match.Keyword,
			"excerpt":    match.Excerpt,
		})
	}
	return out
}

func mergeCategories(existing, incoming []string) []string {
	return normalizeCategories(append(append([]string{}, existing...), incoming...))
}

func mergeMetadata(base map[string]any, overlay map[string]any) map[string]any {
	merged := cloneMetadata(base)
	if merged == nil {
		merged = map[string]any{}
	}
	for key, value := range overlay {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		merged[key] = value
	}
	return merged
}

func normalizeCategories(values []string) []string {
	if values == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	categories := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		value = strings.ReplaceAll(value, " ", "_")
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		categories = append(categories, value)
	}
	sort.Strings(categories)
	return categories
}

func validCategory(category string) bool {
	switch category {
	case "spam",
		"harassment",
		"profanity",
		"hate",
		"self_harm",
		"sexual",
		"violence",
		"illegal_goods",
		"regulated_goods",
		"policy_claim",
		"hallucination_risk",
		"privacy",
		"copyright",
		"platform_policy",
		"fraud",
		"other":
		return true
	default:
		return false
	}
}

func severityRank(severity domain.QueueSeverity) int {
	switch severity {
	case domain.SeverityCritical:
		return 4
	case domain.SeverityHigh:
		return 3
	case domain.SeverityMedium:
		return 2
	case domain.SeverityLow:
		return 1
	default:
		return 0
	}
}

func severityStatusRank(status domain.QueueStatus) int {
	switch status {
	case domain.StatusBlocked:
		return 4
	case domain.StatusEscalated:
		return 3
	case domain.StatusInReview:
		return 2
	case domain.StatusPending:
		return 1
	default:
		return 0
	}
}

func defaultPriority(severity domain.QueueSeverity) int {
	switch severity {
	case domain.SeverityLow:
		return 20
	case domain.SeverityHigh:
		return 80
	case domain.SeverityCritical:
		return 95
	default:
		return 50
	}
}

func contentHash(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

func cloneFloat(value *float64) *float64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneMetadata(metadata map[string]any) map[string]any {
	if metadata == nil {
		return nil
	}
	cloned := make(map[string]any, len(metadata))
	for key, value := range metadata {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		cloned[key] = value
	}
	return cloned
}

func normalizeTimePtr(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	normalized := value.UTC()
	return &normalized
}
