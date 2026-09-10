package usecase

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func lookupString(payload map[string]any, paths ...string) string {
	for _, path := range paths {
		value, ok := lookupAnyPath(payload, path)
		if !ok || value == nil {
			continue
		}
		switch typed := value.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				return trimmed
			}
		case float64:
			if typed == float64(int64(typed)) {
				return strconv.FormatInt(int64(typed), 10)
			}
			return strconv.FormatFloat(typed, 'f', -1, 64)
		case int:
			return strconv.Itoa(typed)
		case int64:
			return strconv.FormatInt(typed, 10)
		case json.Number:
			return typed.String()
		}
	}
	return ""
}

func lookupStringSlice(payload map[string]any, paths ...string) []string {
	for _, path := range paths {
		value, ok := lookupAnyPath(payload, path)
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case []any:
			output := make([]string, 0, len(typed))
			for _, item := range typed {
				if text := anyToString(item); text != "" {
					output = append(output, text)
				}
			}
			if len(output) > 0 {
				return output
			}
		case []string:
			return typed
		case string:
			if text := strings.TrimSpace(typed); text != "" {
				return []string{text}
			}
		}
	}
	return nil
}

func lookupInt(payload map[string]any, paths ...string) int {
	for _, path := range paths {
		value, ok := lookupAnyPath(payload, path)
		if !ok || value == nil {
			continue
		}
		switch typed := value.(type) {
		case int:
			return typed
		case int64:
			return int(typed)
		case float64:
			return int(typed)
		case json.Number:
			if parsed, err := typed.Int64(); err == nil {
				return int(parsed)
			}
		case string:
			parsed, err := strconv.Atoi(strings.TrimSpace(typed))
			if err == nil {
				return parsed
			}
		}
	}
	return 0
}

func lookupBool(payload map[string]any, paths ...string) bool {
	for _, path := range paths {
		value, ok := lookupAnyPath(payload, path)
		if !ok || value == nil {
			continue
		}
		switch typed := value.(type) {
		case bool:
			return typed
		case string:
			parsed, err := strconv.ParseBool(strings.TrimSpace(typed))
			if err == nil {
				return parsed
			}
		case float64:
			return typed > 0
		case int:
			return typed > 0
		}
	}
	return false
}

func lookupMap(payload map[string]any, paths ...string) map[string]any {
	for _, path := range paths {
		value, ok := lookupAnyPath(payload, path)
		if !ok {
			continue
		}
		if mapped, ok := value.(map[string]any); ok {
			return mapped
		}
	}
	return nil
}

func lookupAnyPath(payload map[string]any, path string) (any, bool) {
	if payload == nil || strings.TrimSpace(path) == "" {
		return nil, false
	}

	var current any = payload
	for _, part := range strings.Split(path, ".") {
		switch typed := current.(type) {
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return nil, false
			}
			current = next
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(typed) {
				return nil, false
			}
			current = typed[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func pathVariants(paths []string) []string {
	containers := []string{"", "payload.", "data.", "event.", "value."}
	output := make([]string, 0, len(paths)*len(containers))
	seen := make(map[string]struct{}, len(paths)*len(containers))
	for _, path := range paths {
		for _, container := range containers {
			candidate := container + path
			if _, ok := seen[candidate]; ok {
				continue
			}
			seen[candidate] = struct{}{}
			output = append(output, candidate)
		}
	}
	return output
}

func anyToString(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

func parseAdapterTimestamp(raw string, fallback time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC()
	}
	if numeric, err := strconv.ParseFloat(raw, 64); err == nil {
		if numeric > 1_000_000_000_000 {
			return time.UnixMilli(int64(numeric)).UTC()
		}
		if numeric > 1_000_000_000 {
			return time.Unix(int64(numeric), 0).UTC()
		}
	}
	return fallback.UTC()
}

func stablePayloadHash(payload map[string]any) string {
	raw, err := json.Marshal(payload)
	if err != nil {
		return stableAdapterHash(fmt.Sprintf("%v", payload))
	}
	return stableAdapterHash(string(raw))
}

func stableAdapterHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}
