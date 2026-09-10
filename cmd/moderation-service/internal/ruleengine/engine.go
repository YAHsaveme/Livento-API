package ruleengine

import (
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"regexp"
	"sort"
	"strings"
)

const Version = "keyword-rule-engine-v2"

var productPricePattern = regexp.MustCompile(`\b[0-9]+(k|d|vnd|vn)\b`)

type Action string

const (
	ActionAllow    Action = "allow"
	ActionReview   Action = "review"
	ActionBlock    Action = "block"
	ActionEscalate Action = "escalate"
)

type MatchType string

const (
	MatchPhrase MatchType = "phrase"
	MatchRegex  MatchType = "regex"
)

type Rule struct {
	ID          string
	Name        string
	Description string
	Action      Action
	Category    string
	Severity    domain.QueueSeverity
	RiskScore   float64
	Priority    int
	MatchType   MatchType
	Patterns    []string
	AppliesTo   RuleScope

	compiled []*regexp.Regexp
}

type RuleScope struct {
	Platforms    []string
	SourceTypes  []domain.QueueSourceType
	SubjectTypes []domain.QueueSubjectType
}

type Input struct {
	Platform        string
	SourceType      domain.QueueSourceType
	SubjectType     domain.QueueSubjectType
	ContentText     string
	ContentLanguage string
	Metadata        map[string]any
}

type Match struct {
	RuleID    string               `json:"rule_id"`
	RuleName  string               `json:"rule_name"`
	Action    Action               `json:"action"`
	Category  string               `json:"category"`
	Severity  domain.QueueSeverity `json:"severity"`
	RiskScore float64              `json:"risk_score"`
	Priority  int                  `json:"priority"`
	MatchType MatchType            `json:"match_type"`
	Keyword   string               `json:"keyword,omitempty"`
	Excerpt   string               `json:"excerpt,omitempty"`
	Metadata  map[string]any       `json:"metadata,omitempty"`
}

type Result struct {
	Version      string               `json:"version"`
	Action       Action               `json:"action"`
	Status       domain.QueueStatus   `json:"status,omitempty"`
	Severity     domain.QueueSeverity `json:"severity"`
	Priority     int                  `json:"priority"`
	RiskScore    float64              `json:"risk_score"`
	Categories   []string             `json:"categories,omitempty"`
	PolicyReason string               `json:"policy_reason,omitempty"`
	Matches      []Match              `json:"matches,omitempty"`
	Passed       bool                 `json:"passed"`
}

type Engine struct {
	rules []Rule
}

func NewDefaultEngine() (*Engine, error) {
	return New(DefaultRules())
}

func New(rules []Rule) (*Engine, error) {
	compiled := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		rule.ID = strings.TrimSpace(rule.ID)
		rule.Category = normalizeCategory(rule.Category)
		if rule.ID == "" || rule.Category == "" || rule.Action == "" {
			continue
		}
		if rule.Severity == "" {
			rule.Severity = domain.SeverityMedium
		}
		if rule.Priority == 0 {
			rule.Priority = priorityForSeverity(rule.Severity)
		}
		if rule.RiskScore <= 0 {
			rule.RiskScore = scoreForSeverity(rule.Severity)
		}
		if rule.MatchType == "" {
			rule.MatchType = MatchPhrase
		}
		if rule.MatchType == MatchRegex {
			for _, pattern := range rule.Patterns {
				re, err := regexp.Compile(pattern)
				if err != nil {
					return nil, err
				}
				rule.compiled = append(rule.compiled, re)
			}
		}
		compiled = append(compiled, rule)
	}
	return &Engine{rules: compiled}, nil
}

func (e *Engine) Evaluate(input Input) Result {
	if e == nil {
		e, _ = NewDefaultEngine()
	}

	normalized := normalizeText(input.ContentText)
	result := Result{
		Version:   Version,
		Action:    ActionAllow,
		Severity:  domain.SeverityLow,
		Priority:  0,
		RiskScore: 0,
		Passed:    true,
	}
	if strings.TrimSpace(input.ContentText) == "" {
		return result
	}

	for _, rule := range e.rules {
		if !rule.appliesTo(input) {
			continue
		}
		result.Matches = append(result.Matches, e.matchRule(rule, input.ContentText, normalized)...)
	}
	result.Matches = append(result.Matches, e.heuristicMatches(input, input.ContentText, normalized)...)
	result.Matches = dedupeMatches(result.Matches)
	if len(result.Matches) == 0 {
		return result
	}
	sortMatches(result.Matches)

	result.Passed = false
	result.Categories = aggregateCategories(result.Matches)
	result.RiskScore = aggregateRisk(result.Matches)
	result.Severity = aggregateSeverity(result.Matches)
	result.Priority = aggregatePriority(result.Matches, result.RiskScore)
	result.Action = aggregateAction(result.Matches, result.RiskScore)
	result.Status = statusForAction(result.Action)
	result.PolicyReason = policyReason(result.Action, result.Categories, result.Matches)
	return result
}

func (e *Engine) matchRule(rule Rule, original, normalized string) []Match {
	switch rule.MatchType {
	case MatchRegex:
		return matchRegexRule(rule, original)
	default:
		return matchPhraseRule(rule, original, normalized)
	}
}

func matchPhraseRule(rule Rule, original, normalized string) []Match {
	var matches []Match
	for _, pattern := range rule.Patterns {
		keyword := strings.TrimSpace(pattern)
		if keyword == "" {
			continue
		}
		needle := normalizeText(keyword)
		if needle == "" || !containsNormalizedPhrase(normalized, needle) {
			continue
		}
		matches = append(matches, buildMatch(rule, keyword, excerptAround(original, keyword), nil))
	}
	return matches
}

func matchRegexRule(rule Rule, original string) []Match {
	var matches []Match
	for idx, re := range rule.compiled {
		loc := re.FindStringIndex(original)
		if loc == nil {
			continue
		}
		keyword := ""
		if idx < len(rule.Patterns) {
			keyword = rule.Patterns[idx]
		}
		matches = append(matches, buildMatch(rule, keyword, safeExcerpt(original, loc[0], loc[1]), nil))
	}
	return matches
}

func (e *Engine) heuristicMatches(input Input, original, normalized string) []Match {
	var matches []Match
	if hasRepeatedRune(original, 6) {
		matches = append(matches, buildMatch(heuristicSpamRule(), "repeated_characters", truncateRunes(original, 80), map[string]any{
			"heuristic": "repeated_characters",
		}))
	}
	if hasRepeatedToken(normalized, 4) {
		matches = append(matches, buildMatch(heuristicRepeatedTokenRule(), "repeated_tokens", truncateRunes(original, 80), map[string]any{
			"heuristic": "repeated_tokens",
		}))
	}
	if urlCount(original) >= 2 {
		matches = append(matches, buildMatch(heuristicLinkSpamRule(), "multiple_links", truncateRunes(original, 80), map[string]any{
			"heuristic": "multiple_links",
		}))
	}
	if needsProductFactSource(input, normalized) {
		matches = append(matches, buildMatch(heuristicUnsupportedProductFactRule(), "missing_product_fact_source", truncateRunes(original, 120), map[string]any{
			"heuristic": "missing_product_fact_source",
		}))
	}
	return matches
}

func buildMatch(rule Rule, keyword, excerpt string, metadata map[string]any) Match {
	return Match{
		RuleID:    rule.ID,
		RuleName:  rule.Name,
		Action:    rule.Action,
		Category:  rule.Category,
		Severity:  rule.Severity,
		RiskScore: clamp01(rule.RiskScore),
		Priority:  rule.Priority,
		MatchType: rule.MatchType,
		Keyword:   keyword,
		Excerpt:   excerpt,
		Metadata:  metadata,
	}
}

func (r Rule) appliesTo(input Input) bool {
	if len(r.AppliesTo.Platforms) > 0 && !containsString(r.AppliesTo.Platforms, strings.ToLower(strings.TrimSpace(input.Platform))) {
		return false
	}
	if len(r.AppliesTo.SourceTypes) > 0 && !containsSourceType(r.AppliesTo.SourceTypes, input.SourceType) {
		return false
	}
	if len(r.AppliesTo.SubjectTypes) > 0 && !containsSubjectType(r.AppliesTo.SubjectTypes, input.SubjectType) {
		return false
	}
	return true
}

func aggregateCategories(matches []Match) []string {
	seen := map[string]struct{}{}
	categories := make([]string, 0, len(matches))
	for _, match := range matches {
		category := normalizeCategory(match.Category)
		if category == "" {
			continue
		}
		if _, exists := seen[category]; exists {
			continue
		}
		seen[category] = struct{}{}
		categories = append(categories, category)
	}
	sort.Strings(categories)
	return categories
}

func aggregateRisk(matches []Match) float64 {
	risk := 0.0
	for _, match := range matches {
		score := clamp01(match.RiskScore)
		risk = 1 - ((1 - risk) * (1 - score))
	}
	return roundRisk(risk)
}

func aggregateSeverity(matches []Match) domain.QueueSeverity {
	out := domain.SeverityLow
	for _, match := range matches {
		if severityRank(match.Severity) > severityRank(out) {
			out = match.Severity
		}
	}
	return out
}

func aggregatePriority(matches []Match, risk float64) int {
	priority := int(risk * 100)
	for _, match := range matches {
		if match.Priority > priority {
			priority = match.Priority
		}
	}
	if priority > 100 {
		return 100
	}
	if priority < 0 {
		return 0
	}
	return priority
}
