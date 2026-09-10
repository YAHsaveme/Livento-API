package ruleengine

import (
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"sort"
	"strings"
)

func priorityForSeverity(severity domain.QueueSeverity) int {
	switch severity {
	case domain.SeverityCritical:
		return 95
	case domain.SeverityHigh:
		return 80
	case domain.SeverityMedium:
		return 50
	default:
		return 20
	}
}

func actionRank(action Action) int {
	switch action {
	case ActionBlock:
		return 4
	case ActionEscalate:
		return 3
	case ActionReview:
		return 2
	default:
		return 1
	}
}

func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func roundRisk(value float64) float64 {
	return float64(int(value*1000+0.5)) / 1000
}

func sortMatches(matches []Match) {
	sort.SliceStable(matches, func(i, j int) bool {
		left := matches[i]
		right := matches[j]
		if actionRank(left.Action) != actionRank(right.Action) {
			return actionRank(left.Action) > actionRank(right.Action)
		}
		if severityRank(left.Severity) != severityRank(right.Severity) {
			return severityRank(left.Severity) > severityRank(right.Severity)
		}
		if left.Priority != right.Priority {
			return left.Priority > right.Priority
		}
		if left.RiskScore != right.RiskScore {
			return left.RiskScore > right.RiskScore
		}
		return left.RuleID < right.RuleID
	})
}

func dedupeMatches(matches []Match) []Match {
	if len(matches) < 2 {
		return matches
	}
	seen := map[string]struct{}{}
	out := make([]Match, 0, len(matches))
	for _, match := range matches {
		key := strings.Join([]string{match.RuleID, match.Keyword, match.Excerpt}, "\x00")
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, match)
	}
	return out
}

func needsProductFactSource(input Input, normalized string) bool {
	if !sourceOrSubjectNeedsFactSource(input) || !hasProductFactCue(normalized) {
		return false
	}
	if metadataBool(input.Metadata,
		"catalog_verified",
		"facts_verified",
		"product_context_verified",
		"policy.product_facts_verified",
		"product_context.verified",
	) {
		return false
	}
	if metadataString(input.Metadata,
		"catalog_snapshot_id",
		"product_context_id",
		"product_source_id",
		"facts_source_id",
		"policy.product_fact_source_id",
	) != "" {
		return false
	}
	return true
}

func sourceOrSubjectNeedsFactSource(input Input) bool {
	if input.SourceType == domain.SourceTypeAIOutput {
		return true
	}
	switch input.SubjectType {
	case domain.SubjectTypeReply, domain.SubjectTypeScript, domain.SubjectTypeProductClaim:
		return true
	default:
		return false
	}
}

func hasProductFactCue(normalized string) bool {
	cues := []string{
		"gia", "gia chi", "dong gia", "con hang", "het hang", "san co", "bao hanh",
		"doi tra", "mien phi ship", "freeship", "khuyen mai", "giam gia", "flash sale",
		"chinh hang", "auth", "hang that", "xuat xu", "size", "mau", "ton kho",
	}
	for _, cue := range cues {
		if containsNormalizedPhrase(normalized, cue) {
			return true
		}
	}
	return productPricePattern.MatchString(normalized)
}

func metadataBool(metadata map[string]any, keys ...string) bool {
	value, ok := metadataValue(metadata, keys...)
	if !ok {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "y", "on", "verified":
			return true
		default:
			return false
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	default:
		return false
	}
}

func metadataString(metadata map[string]any, keys ...string) string {
	value, ok := metadataValue(metadata, keys...)
	if !ok {
		return ""
	}
	if str, ok := value.(string); ok {
		return strings.TrimSpace(str)
	}
	return ""
}

func metadataValue(metadata map[string]any, keys ...string) (any, bool) {
	if len(metadata) == 0 {
		return nil, false
	}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if value, ok := metadata[key]; ok {
			return value, true
		}
		current := any(metadata)
		found := true
		for _, part := range strings.Split(key, ".") {
			m, ok := current.(map[string]any)
			if !ok {
				found = false
				break
			}
			current, ok = m[part]
			if !ok {
				found = false
				break
			}
		}
		if found {
			return current, true
		}
	}
	return nil, false
}

func heuristicSpamRule() Rule {
	return Rule{
		ID:        "heuristic_repeated_characters",
		Name:      "Repeated character spam",
		Action:    ActionEscalate,
		Category:  "spam",
		Severity:  domain.SeverityMedium,
		RiskScore: 0.45,
		Priority:  55,
		MatchType: MatchRegex,
	}
}

func heuristicRepeatedTokenRule() Rule {
	return Rule{
		ID:        "heuristic_repeated_tokens",
		Name:      "Repeated token spam",
		Action:    ActionEscalate,
		Category:  "spam",
		Severity:  domain.SeverityMedium,
		RiskScore: 0.5,
		Priority:  58,
		MatchType: MatchRegex,
	}
}

func heuristicLinkSpamRule() Rule {
	return Rule{
		ID:        "heuristic_multiple_links",
		Name:      "Multiple external links",
		Action:    ActionBlock,
		Category:  "fraud",
		Severity:  domain.SeverityHigh,
		RiskScore: 0.82,
		Priority:  88,
		MatchType: MatchRegex,
	}
}

func heuristicUnsupportedProductFactRule() Rule {
	return Rule{
		ID:        "heuristic_missing_product_fact_source",
		Name:      "Unsupported AI product fact",
		Action:    ActionEscalate,
		Category:  "hallucination_risk",
		Severity:  domain.SeverityHigh,
		RiskScore: 0.79,
		Priority:  87,
		MatchType: MatchRegex,
	}
}
