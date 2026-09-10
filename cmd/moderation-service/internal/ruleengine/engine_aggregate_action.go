package ruleengine

import (
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"strings"
	"unicode"
	"unicode/utf8"
)

func aggregateAction(matches []Match, risk float64) Action {
	action := ActionReview
	for _, match := range matches {
		if match.Action == ActionBlock {
			return ActionBlock
		}
		if match.Action == ActionEscalate {
			action = ActionEscalate
		}
	}
	if risk >= 0.85 {
		return ActionBlock
	}
	if risk >= 0.55 {
		return ActionEscalate
	}
	return action
}

func statusForAction(action Action) domain.QueueStatus {
	switch action {
	case ActionBlock:
		return domain.StatusBlocked
	case ActionEscalate:
		return domain.StatusEscalated
	case ActionReview:
		return domain.StatusInReview
	default:
		return ""
	}
}

func policyReason(action Action, categories []string, matches []Match) string {
	if len(matches) == 0 {
		return ""
	}
	top := matches[0]
	return strings.TrimSpace(strings.Join([]string{
		"rule_engine",
		string(action),
		strings.Join(categories, ","),
		top.RuleID,
	}, ":"))
}

func normalizeText(value string) string {
	value = strings.TrimSpace(value)
	value = foldLegacyVietnameseMojibake(value)
	value = strings.ToLower(value)
	value = foldVietnameseAccents(value)
	value = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		default:
			return ' '
		}
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	return normalizeLeetspeak(value)
}

func normalizeLeetspeak(value string) string {
	replacer := strings.NewReplacer(
		"0", "o",
		"1", "i",
		"3", "e",
		"4", "a",
		"5", "s",
		"7", "t",
		"@", "a",
		"$", "s",
	)
	return replacer.Replace(value)
}

func foldLegacyVietnameseMojibake(value string) string {
	replacer := strings.NewReplacer(
		"\u00c3\u00a1", "a", "\u00c3\u00a0", "a", "\u00c3\u00a3", "a", "\u00c3\u00a2", "a", "\u00c4\u0192", "a",
		"\u00c3\u00a9", "e", "\u00c3\u00a8", "e", "\u00c3\u00aa", "e",
		"\u00c3\u00ad", "i", "\u00c3\u00ac", "i", "\u00c4\u00a9", "i",
		"\u00c3\u00b3", "o", "\u00c3\u00b2", "o", "\u00c3\u00b5", "o", "\u00c3\u00b4", "o", "\u00c6\u00a1", "o",
		"\u00c3\u00ba", "u", "\u00c3\u00b9", "u", "\u00c5\u00a9", "u", "\u00c6\u00b0", "u",
		"\u00c3\u00bd", "y", "\u00c4\u2018", "d",
		"\u00e1\u00ba\u00a3", "a", "\u00e1\u00ba\u00a1", "a", "\u00e1\u00ba\u00af", "a", "\u00e1\u00ba\u00b1", "a", "\u00e1\u00ba\u00b3", "a", "\u00e1\u00ba\u00b5", "a", "\u00e1\u00ba\u00b7", "a", "\u00e1\u00ba\u00a5", "a", "\u00e1\u00ba\u00a7", "a", "\u00e1\u00ba\u00a9", "a", "\u00e1\u00ba\u00ab", "a", "\u00e1\u00ba\u00ad", "a",
		"\u00e1\u00ba\u00bb", "e", "\u00e1\u00ba\u00bd", "e", "\u00e1\u00ba\u00b9", "e", "\u00e1\u00bb\u0081", "e", "\u00e1\u00bb\u0083", "e", "\u00e1\u00bb\u0085", "e", "\u00e1\u00bb\u0087", "e",
		"\u00e1\u00bb\u0089", "i", "\u00e1\u00bb\u008b", "i",
		"\u00e1\u00bb\u008f", "o", "\u00e1\u00bb\u008d", "o", "\u00e1\u00bb\u0091", "o", "\u00e1\u00bb\u0093", "o", "\u00e1\u00bb\u0095", "o", "\u00e1\u00bb\u0097", "o", "\u00e1\u00bb\u0099", "o", "\u00e1\u00bb\u009b", "o", "\u00e1\u00bb\u009d", "o", "\u00e1\u00bb\u009f", "o", "\u00e1\u00bb\u00a1", "o", "\u00e1\u00bb\u00a3", "o",
		"\u00e1\u00bb\u00a7", "u", "\u00e1\u00bb\u00a5", "u", "\u00e1\u00bb\u00a9", "u", "\u00e1\u00bb\u00ab", "u", "\u00e1\u00bb\u00ad", "u", "\u00e1\u00bb\u00af", "u", "\u00e1\u00bb\u00b1", "u",
		"\u00e1\u00bb\u00b3", "y", "\u00e1\u00bb\u00b7", "y", "\u00e1\u00bb\u00b9", "y", "\u00e1\u00bb\u00b5", "y",
	)
	return replacer.Replace(value)
}

func foldVietnameseAccents(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch r {
		case '\u00e1', '\u00e0', '\u1ea3', '\u00e3', '\u1ea1', '\u0103', '\u1eaf', '\u1eb1', '\u1eb3', '\u1eb5', '\u1eb7', '\u00e2', '\u1ea5', '\u1ea7', '\u1ea9', '\u1eab', '\u1ead':
			b.WriteRune('a')
		case '\u0111':
			b.WriteRune('d')
		case '\u00e9', '\u00e8', '\u1ebb', '\u1ebd', '\u1eb9', '\u00ea', '\u1ebf', '\u1ec1', '\u1ec3', '\u1ec5', '\u1ec7':
			b.WriteRune('e')
		case '\u00ed', '\u00ec', '\u1ec9', '\u0129', '\u1ecb':
			b.WriteRune('i')
		case '\u00f3', '\u00f2', '\u1ecf', '\u00f5', '\u1ecd', '\u00f4', '\u1ed1', '\u1ed3', '\u1ed5', '\u1ed7', '\u1ed9', '\u01a1', '\u1edb', '\u1edd', '\u1edf', '\u1ee1', '\u1ee3':
			b.WriteRune('o')
		case '\u00fa', '\u00f9', '\u1ee7', '\u0169', '\u1ee5', '\u01b0', '\u1ee9', '\u1eeb', '\u1eed', '\u1eef', '\u1ef1':
			b.WriteRune('u')
		case '\u00fd', '\u1ef3', '\u1ef7', '\u1ef9', '\u1ef5':
			b.WriteRune('y')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func foldVietnamese(value string) string {
	replacer := strings.NewReplacer(
		"á", "a", "à", "a", "ả", "a", "ã", "a", "ạ", "a", "ă", "a", "ắ", "a", "ằ", "a", "ẳ", "a", "ẵ", "a", "ặ", "a", "â", "a", "ấ", "a", "ầ", "a", "ẩ", "a", "ẫ", "a", "ậ", "a",
		"đ", "d",
		"é", "e", "è", "e", "ẻ", "e", "ẽ", "e", "ẹ", "e", "ê", "e", "ế", "e", "ề", "e", "ể", "e", "ễ", "e", "ệ", "e",
		"í", "i", "ì", "i", "ỉ", "i", "ĩ", "i", "ị", "i",
		"ó", "o", "ò", "o", "ỏ", "o", "õ", "o", "ọ", "o", "ô", "o", "ố", "o", "ồ", "o", "ổ", "o", "ỗ", "o", "ộ", "o", "ơ", "o", "ớ", "o", "ờ", "o", "ở", "o", "ỡ", "o", "ợ", "o",
		"ú", "u", "ù", "u", "ủ", "u", "ũ", "u", "ụ", "u", "ư", "u", "ứ", "u", "ừ", "u", "ử", "u", "ữ", "u", "ự", "u",
		"ý", "y", "ỳ", "y", "ỷ", "y", "ỹ", "y", "ỵ", "y",
	)
	return replacer.Replace(value)
}

func containsPhrase(haystack, needle string) bool {
	haystack = " " + haystack + " "
	needle = " " + needle + " "
	return strings.Contains(haystack, needle)
}

func containsNormalizedPhrase(haystack, needle string) bool {
	if containsPhrase(haystack, needle) {
		return true
	}
	compactNeedle := compactNormalized(needle)
	if len(compactNeedle) < 4 {
		return false
	}
	return strings.Contains(compactNormalized(haystack), compactNeedle)
}

func compactNormalized(value string) string {
	return strings.ReplaceAll(value, " ", "")
}

func excerptAround(original, keyword string) string {
	if strings.TrimSpace(keyword) == "" {
		return truncateRunes(original, 120)
	}
	lowerOriginal := strings.ToLower(original)
	lowerKeyword := strings.ToLower(keyword)
	idx := strings.Index(lowerOriginal, lowerKeyword)
	if idx < 0 {
		return truncateRunes(original, 120)
	}
	return safeExcerpt(original, idx, idx+len(keyword))
}

func safeExcerpt(original string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(original) {
		end = len(original)
	}
	for start > 0 && !utf8.RuneStart(original[start]) {
		start--
	}
	for end < len(original) && !utf8.RuneStart(original[end]) {
		end++
	}
	prefix := start - 40
	if prefix < 0 {
		prefix = 0
	}
	suffix := end + 40
	if suffix > len(original) {
		suffix = len(original)
	}
	return strings.TrimSpace(original[prefix:suffix])
}

func truncateRunes(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}

func urlCount(value string) int {
	count := 0
	for _, field := range strings.Fields(strings.ToLower(value)) {
		field = strings.Trim(field, ".,;:!?()[]{}<>\"'")
		if strings.HasPrefix(field, "http") || strings.HasPrefix(field, "www") || strings.Contains(field, ".com") || strings.Contains(field, ".vn") {
			count++
		}
	}
	return count
}

func hasRepeatedRune(value string, threshold int) bool {
	var previous rune
	count := 0
	for _, current := range strings.ToLower(value) {
		if unicode.IsSpace(current) {
			previous = 0
			count = 0
			continue
		}
		if current == previous {
			count++
		} else {
			previous = current
			count = 1
		}
		if count >= threshold {
			return true
		}
	}
	return false
}

func hasRepeatedToken(normalized string, threshold int) bool {
	fields := strings.Fields(normalized)
	if threshold <= 1 || len(fields) < threshold {
		return false
	}
	previous := ""
	count := 0
	for _, field := range fields {
		if len(field) < 2 {
			previous = ""
			count = 0
			continue
		}
		if field == previous {
			count++
		} else {
			previous = field
			count = 1
		}
		if count >= threshold {
			return true
		}
	}
	return false
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), needle) {
			return true
		}
	}
	return false
}

func containsSourceType(values []domain.QueueSourceType, needle domain.QueueSourceType) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func containsSubjectType(values []domain.QueueSubjectType, needle domain.QueueSubjectType) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func normalizeCategory(value string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), " ", "_")
}

func severityRank(severity domain.QueueSeverity) int {
	switch severity {
	case domain.SeverityCritical:
		return 4
	case domain.SeverityHigh:
		return 3
	case domain.SeverityMedium:
		return 2
	default:
		return 1
	}
}

func scoreForSeverity(severity domain.QueueSeverity) float64 {
	switch severity {
	case domain.SeverityCritical:
		return 0.95
	case domain.SeverityHigh:
		return 0.75
	case domain.SeverityMedium:
		return 0.45
	default:
		return 0.2
	}
}
