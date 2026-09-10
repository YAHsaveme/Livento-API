package auditlog

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

const redactedValue = "[REDACTED]"

var sensitiveKeyParts = []string{
	"access_token",
	"api_key",
	"apikey",
	"authorization",
	"bearer",
	"client_secret",
	"cookie",
	"csrf",
	"jwt",
	"password",
	"private_key",
	"refresh_token",
	"secret",
	"session",
	"signature",
	"token",
}

func sanitizeMetadata(metadata map[string]any, maxBytes int) map[string]any {
	if len(metadata) == 0 {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxMetadataBytes
	}
	sanitized := sanitizeMap(metadata, 0)
	if sanitized == nil {
		return nil
	}
	body, _ := json.Marshal(sanitized)
	if len(body) <= maxBytes {
		return sanitized
	}
	return map[string]any{
		"truncated": true,
		"reason":    "metadata exceeded audit log limit",
		"bytes":     len(body),
	}
}

func sanitizeMap(in map[string]any, depth int) map[string]any {
	if len(in) == 0 {
		return nil
	}
	if depth >= defaultMaxDepth {
		return map[string]any{"truncated": true}
	}
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make(map[string]any, len(in))
	for _, key := range keys {
		normalizedKey := strings.TrimSpace(key)
		if normalizedKey == "" {
			continue
		}
		if isSensitiveKey(normalizedKey) {
			out[normalizedKey] = redactedValue
			continue
		}
		out[normalizedKey] = sanitizeValue(in[key], depth+1)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeValue(value any, depth int) any {
	if value == nil {
		return nil
	}
	if depth >= defaultMaxDepth {
		return "[TRUNCATED_DEPTH]"
	}
	switch v := value.(type) {
	case map[string]any:
		return sanitizeMap(v, depth)
	case map[string]string:
		converted := make(map[string]any, len(v))
		for key, val := range v {
			converted[key] = val
		}
		return sanitizeMap(converted, depth)
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, sanitizeValue(item, depth+1))
		}
		return out
	case []string:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, sanitizeValue(item, depth+1))
		}
		return out
	case string:
		return sanitizeString(v)
	case fmt.Stringer:
		return sanitizeString(v.String())
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return value
	}
}

func sanitizeString(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "basic ") {
		return redactedValue
	}
	if parsed, err := url.Parse(value); err == nil && parsed.RawQuery != "" {
		query := parsed.Query()
		changed := false
		for key := range query {
			if isSensitiveKey(key) {
				query.Set(key, redactedValue)
				changed = true
			}
		}
		if changed {
			parsed.RawQuery = query.Encode()
			return truncateString(parsed.String(), defaultMaxStringLength)
		}
	}
	return truncateString(value, defaultMaxStringLength)
}

func isSensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	normalized = strings.ReplaceAll(normalized, ".", "_")
	for _, part := range sensitiveKeyParts {
		if normalized == part || strings.Contains(normalized, part) {
			return true
		}
	}
	return false
}

func truncateString(value string, limit int) string {
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "...[TRUNCATED]"
}
