package usecase

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

const syntheticEventIDPrefix = "synthetic:"

func NormalizeUsageEvent(busEvent eventbus.Event, now time.Time) (domain.UsageEvent, []domain.UsageLedgerEntry, *domain.RecordUsageResult, error) {
	payload := normalizePayload(busEvent.Payload)
	eventType := firstNonEmpty(
		busEvent.EventType,
		payloadString(payload, "event_type", "eventType", "ai_event_type", "aiEventType"),
	)
	if !domain.IsSupportedUsageSourceEvent(eventType) {
		return domain.UsageEvent{}, nil, skippedResult(busEvent, eventType, "unsupported_event_type"), nil
	}

	innerPayload := nestedMap(payload, "payload")
	tenantID := firstNonEmpty(
		busEvent.TenantID,
		payloadString(payload, "tenant_id", "tenantId"),
		payloadString(innerPayload, "tenant_id", "tenantId"),
	)
	if tenantID == "" {
		return domain.UsageEvent{}, nil, skippedResult(busEvent, eventType, "missing_tenant_id"), domain.ErrUsageEventInvalid
	}

	sourceEventID := firstNonEmpty(
		busEvent.EventID,
		payloadString(payload, "event_id", "eventId"),
		payloadString(innerPayload, "event_id", "eventId"),
	)
	if sourceEventID == "" {
		sourceEventID = syntheticEventID(payload)
	}

	occurredAt := busEvent.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = firstTimestamp(payload, innerPayload, now)
	}
	occurredAt = occurredAt.UTC()

	usageMap, resultMap, metricSources := usageMetricSources(payload, innerPayload)
	costUSD := domain.Money(0)
	costIdempotencyKey := ""
	if rawCost, ok := firstNumber(metricSources, "cost_usd", "costUsd", "total_cost_usd", "totalCostUsd", "billed_cost_usd", "billedCostUsd"); ok {
		parsedCost, err := domain.MoneyFromFloatUSD(rawCost)
		if err != nil {
			return domain.UsageEvent{}, nil, nil, fmt.Errorf("%w: cost_usd is invalid", domain.ErrUsageEventInvalid)
		}
		costUSD = parsedCost
		costIdempotencyKey = firstNonEmpty(
			payloadString(usageMap, "cost_idempotency_key", "costIdempotencyKey", "charge_id", "chargeId", "usage_id", "usageId", "billing_event_id", "billingEventId"),
			payloadString(innerPayload, "cost_idempotency_key", "costIdempotencyKey", "charge_id", "chargeId", "usage_id", "usageId", "billing_event_id", "billingEventId"),
			payloadString(payload, "cost_idempotency_key", "costIdempotencyKey", "charge_id", "chargeId", "usage_id", "usageId", "billing_event_id", "billingEventId"),
			sourceEventID,
		)
	}
	event := domain.UsageEvent{
		ID:                 stableUUID("usage-event", tenantID, sourceEventID),
		TenantID:           tenantID,
		SourceEventID:      sourceEventID,
		EventType:          eventType,
		EventVersion:       firstNonEmpty(busEvent.EventVersion, payloadString(payload, "event_version", "eventVersion"), domain.DefaultEventVersion),
		RequestID:          firstNonEmpty(payloadString(payload, "request_id", "requestId"), payloadString(innerPayload, "request_id", "requestId")),
		CorrelationID:      firstNonEmpty(busEvent.CorrelationID, payloadString(payload, "correlation_id", "correlationId")),
		SessionID:          firstNonEmpty(busEvent.SessionID, payloadString(payload, "session_id", "sessionId", "stream_id", "streamId"), payloadString(innerPayload, "session_id", "sessionId", "stream_id", "streamId")),
		AISessionID:        firstNonEmpty(payloadString(payload, "ai_session_id", "aiSessionId"), payloadString(innerPayload, "ai_session_id", "aiSessionId")),
		AIJobID:            firstNonEmpty(payloadString(payload, "ai_job_id", "aiJobId", "job_id", "jobId"), payloadString(innerPayload, "ai_job_id", "aiJobId", "job_id", "jobId"), payloadString(usageMap, "job_id", "jobId")),
		Source:             "kafka",
		SourcePayloadHash:  payloadHash(payload),
		Status:             domain.UsageStatusRecorded,
		CostUSD:            costUSD,
		CostIdempotencyKey: costIdempotencyKey,
		Metadata:           eventMetadata(eventType, payload, innerPayload, usageMap, resultMap),
		OccurredAt:         occurredAt,
		RecordedAt:         now.UTC(),
		CreatedAt:          now.UTC(),
	}

	entries := buildLedgerEntries(event, usageMap, resultMap, metricSources, now.UTC())
	if len(entries) == 0 && event.CostUSD == 0 {
		result := skippedResult(busEvent, eventType, "no_billable_usage")
		result.TenantID = tenantID
		result.SourceEventID = sourceEventID
		return event, nil, result, nil
	}
	return event, entries, nil, nil
}

func buildLedgerEntries(event domain.UsageEvent, usageMap map[string]any, resultMap map[string]any, metricSources []map[string]any, now time.Time) []domain.UsageLedgerEntry {
	entries := make([]domain.UsageLedgerEntry, 0, 6)

	inputTokens, _ := firstNumber(metricSources, "input_tokens", "inputTokens", "prompt_tokens", "promptTokens")
	outputTokens, _ := firstNumber(metricSources, "output_tokens", "outputTokens", "completion_tokens", "completionTokens")
	totalTokens, ok := firstNumber(metricSources, "total_tokens", "totalTokens", "tokens")
	if !ok || totalTokens <= 0 {
		totalTokens = inputTokens + outputTokens
	}
	addEntry(&entries, event, domain.UsageTypeTokens, totalTokens, domain.UnitToken, usageMetadata(event, usageMap, resultMap, map[string]any{
		"input_tokens":  sanitizeNumber(inputTokens),
		"output_tokens": sanitizeNumber(outputTokens),
	}))

	if seconds, ok := firstSeconds(metricSources, "tts_seconds", "ttsSeconds", "audio_seconds", "audioSeconds"); ok {
		addEntry(&entries, event, domain.UsageTypeTTSSeconds, seconds, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	} else if seconds, ok := firstMilliseconds(metricSources, "audio_duration_ms", "audioDurationMs", "tts_duration_ms", "ttsDurationMs"); ok {
		addEntry(&entries, event, domain.UsageTypeTTSSeconds, seconds, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	} else if resultDuration, ok := resultDurationSeconds(resultMap); ok && hasNonEmptyString(resultMap, "audio_url", "audioUrl") && !hasNonEmptyString(resultMap, "video_url", "videoUrl") {
		addEntry(&entries, event, domain.UsageTypeTTSSeconds, resultDuration, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	}

	if characters, ok := firstNumber(metricSources, "tts_characters", "ttsCharacters", "characters", "character_count", "characterCount"); ok {
		addEntry(&entries, event, domain.UsageTypeTTSCharacters, characters, domain.UnitCharacter, usageMetadata(event, usageMap, resultMap, nil))
	}

	if seconds, ok := firstSeconds(metricSources, "recording_seconds", "recordingSeconds", "video_seconds", "videoSeconds"); ok {
		addEntry(&entries, event, domain.UsageTypeRecordingSeconds, seconds, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	} else if seconds, ok := firstMilliseconds(metricSources, "video_duration_ms", "videoDurationMs", "recording_duration_ms", "recordingDurationMs"); ok {
		addEntry(&entries, event, domain.UsageTypeRecordingSeconds, seconds, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	} else if resultDuration, ok := resultDurationSeconds(resultMap); ok && hasNonEmptyString(resultMap, "video_url", "videoUrl") {
		addEntry(&entries, event, domain.UsageTypeRecordingSeconds, resultDuration, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	}

	if seconds, ok := firstSeconds(metricSources, "rtc_participant_seconds", "rtcParticipantSeconds", "participant_seconds", "participantSeconds"); ok {
		addEntry(&entries, event, domain.UsageTypeRTCParticipantSeconds, seconds, domain.UnitParticipant, usageMetadata(event, usageMap, resultMap, nil))
	}

	if gbDays, ok := firstNumber(metricSources, "storage_gb_days", "storageGbDays", "storageGBDays"); ok {
		addEntry(&entries, event, domain.UsageTypeStorageGBDays, gbDays, domain.UnitGBDay, usageMetadata(event, usageMap, resultMap, nil))
	}

	if seconds, ok := firstSeconds(metricSources, "gpu_seconds", "gpuSeconds"); ok {
		addEntry(&entries, event, domain.UsageTypeGPUSeconds, seconds, domain.UnitSecond, usageMetadata(event, usageMap, resultMap, nil))
	}

	for i := range entries {
		entries[i].CreatedAt = now
	}
	return entries
}

func addEntry(entries *[]domain.UsageLedgerEntry, event domain.UsageEvent, usageType string, quantity float64, unit string, metadata map[string]any) {
	if quantity <= 0 || math.IsNaN(quantity) || math.IsInf(quantity, 0) {
		return
	}
	quantity = sanitizeNumber(quantity)
	key := stableEntryKey(event.TenantID, event.SourceEventID, event.EventType, usageType)
	entry := domain.UsageLedgerEntry{
		ID:               stableUUID("usage-ledger-entry", key),
		TenantID:         event.TenantID,
		SourceEventID:    event.SourceEventID,
		UsageType:        usageType,
		Quantity:         quantity,
		Unit:             unit,
		BillableQuantity: quantity,
		IdempotencyKey:   key,
		Metadata:         metadata,
		OccurredAt:       event.OccurredAt,
	}
	*entries = append(*entries, entry)
}

func usageMetricSources(payload map[string]any, innerPayload map[string]any) (map[string]any, map[string]any, []map[string]any) {
	if innerPayload == nil {
		innerPayload = payload
	}
	usageMap := nestedMap(innerPayload, "usage")
	if usageMap == nil {
		usageMap = nestedMap(payload, "usage")
	}
	if usageMap == nil {
		usageMap = innerPayload
	}
	resultMap := nestedMap(innerPayload, "result")
	if resultMap == nil {
		resultMap = nestedMap(payload, "result")
	}
	if resultMap == nil {
		resultMap = map[string]any{}
	}

	sources := make([]map[string]any, 0, 4)
	for _, source := range []map[string]any{usageMap, innerPayload, payload, resultMap} {
		if source != nil {
			sources = append(sources, source)
		}
	}
	return usageMap, resultMap, sources
}

func eventMetadata(eventType string, payload map[string]any, innerPayload map[string]any, usageMap map[string]any, resultMap map[string]any) map[string]any {
	metadata := map[string]any{
		"source_event_type": eventType,
	}
	if aiEventType := payloadString(payload, "ai_event_type", "aiEventType"); aiEventType != "" {
		metadata["ai_event_type"] = aiEventType
	}
	sources := []map[string]any{usageMap, innerPayload, payload, resultMap}
	putString(metadata, "model_id", sources, "model_id", "modelId", "model")
	putString(metadata, "provider", sources, "provider", "vendor")
	putNumber(metadata, "input_tokens", sources, "input_tokens", "inputTokens", "prompt_tokens", "promptTokens")
	putNumber(metadata, "output_tokens", sources, "output_tokens", "outputTokens", "completion_tokens", "completionTokens")
	putNumber(metadata, "total_tokens", sources, "total_tokens", "totalTokens", "tokens")
	putNumber(metadata, "tts_characters", sources, "tts_characters", "ttsCharacters", "characters", "character_count", "characterCount")
	putNumber(metadata, "audio_duration_ms", sources, "audio_duration_ms", "audioDurationMs", "tts_duration_ms", "ttsDurationMs")
	putNumber(metadata, "video_duration_ms", sources, "video_duration_ms", "videoDurationMs", "recording_duration_ms", "recordingDurationMs")
	putNumber(metadata, "gpu_seconds", sources, "gpu_seconds", "gpuSeconds")
	putNumber(metadata, "latency_ms", sources, "latency_ms", "latencyMs")
	putNumber(metadata, "storage_bytes", sources, "storage_bytes", "storageBytes")
	putNumber(metadata, "cost_usd", sources, "cost_usd", "costUsd", "total_cost_usd", "totalCostUsd", "billed_cost_usd", "billedCostUsd")
	return metadata
}

func usageMetadata(event domain.UsageEvent, usageMap map[string]any, resultMap map[string]any, extra map[string]any) map[string]any {
	metadata := cloneMap(event.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["source_event_id"] = event.SourceEventID
	if event.RequestID != "" {
		metadata["request_id"] = event.RequestID
	}
	if event.SessionID != "" {
		metadata["session_id"] = event.SessionID
	}
	if event.AISessionID != "" {
		metadata["ai_session_id"] = event.AISessionID
	}
	if event.AIJobID != "" {
		metadata["ai_job_id"] = event.AIJobID
	}
	if hasNonEmptyString(resultMap, "video_url", "videoUrl") {
		metadata["has_video_artifact"] = true
	}
	if hasNonEmptyString(resultMap, "audio_url", "audioUrl") {
		metadata["has_audio_artifact"] = true
	}
	if usageMap != nil {
		putString(metadata, "model_id", []map[string]any{usageMap}, "model_id", "modelId", "model")
	}
	for key, value := range extra {
		if value != nil {
			metadata[key] = value
		}
	}
	return metadata
}

func skippedResult(busEvent eventbus.Event, _ string, reason string) *domain.RecordUsageResult {
	return &domain.RecordUsageResult{
		Status:          domain.ResultStatusSkipped,
		TenantID:        busEvent.TenantID,
		SourceEventID:   busEvent.EventID,
		EntriesReceived: 0,
		EntriesInserted: 0,
		Skipped:         true,
		SkipReason:      reason,
	}
}

func normalizePayload(payload any) map[string]any {
	switch typed := payload.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		return cloneMap(typed)
	case map[string]string:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = value
		}
		return out
	default:
		b, err := json.Marshal(typed)
		if err != nil {
			return map[string]any{"value": typed}
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			return map[string]any{"value": typed}
		}
		return out
	}
}

func nestedMap(payload map[string]any, key string) map[string]any {
	if payload == nil {
		return nil
	}
	value, ok := payload[key]
	if !ok {
		return nil
	}
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case map[string]string:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = v
		}
		return out
	default:
		b, err := json.Marshal(typed)
		if err != nil {
			return nil
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil
		}
		return out
	}
}

func firstNumber(sources []map[string]any, keys ...string) (float64, bool) {
	for _, source := range sources {
		if source == nil {
			continue
		}
		for _, key := range keys {
			value, ok := source[key]
			if !ok {
				continue
			}
			number, ok := numericValue(value)
			if ok && number > 0 {
				return number, true
			}
		}
	}
	return 0, false
}

func firstSeconds(sources []map[string]any, keys ...string) (float64, bool) {
	value, ok := firstNumber(sources, keys...)
	if !ok {
		return 0, false
	}
	return value, true
}

func firstMilliseconds(sources []map[string]any, keys ...string) (float64, bool) {
	value, ok := firstNumber(sources, keys...)
	if !ok {
		return 0, false
	}
	return sanitizeNumber(value / 1000), true
}

func resultDurationSeconds(resultMap map[string]any) (float64, bool) {
	return firstMilliseconds([]map[string]any{resultMap}, "duration_ms", "durationMs")
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case json.Number:
		number, err := typed.Float64()
		return number, err == nil
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return number, err == nil
	default:
		return 0, false
	}
}

func firstTimestamp(payload map[string]any, innerPayload map[string]any, fallback time.Time) time.Time {
	for _, source := range []map[string]any{payload, innerPayload} {
		if source == nil {
			continue
		}
		for _, key := range []string{"occurred_at", "occurredAt", "timestamp", "created_at", "createdAt"} {
			if ts, ok := timestampValue(source[key]); ok {
				return ts.UTC()
			}
		}
	}
	return fallback.UTC()
}

func timestampValue(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed, !typed.IsZero()
	case string:
		raw := strings.TrimSpace(typed)
		if raw == "" {
			return time.Time{}, false
		}
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed, true
		}
		if unixSeconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return unixTime(unixSeconds), true
		}
	case int64:
		return unixTime(typed), true
	case int:
		return unixTime(int64(typed)), true
	case float64:
		return unixTime(int64(typed)), true
	}
	return time.Time{}, false
}

func unixTime(value int64) time.Time {
	if value > 1_000_000_000_000 {
		return time.UnixMilli(value).UTC()
	}
	return time.Unix(value, 0).UTC()
}

func payloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := payload[key]
		if !ok {
			continue
		}
		if s, ok := value.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func putString(metadata map[string]any, outputKey string, sources []map[string]any, keys ...string) {
	for _, source := range sources {
		if value := payloadString(source, keys...); value != "" {
			metadata[outputKey] = value
			return
		}
	}
}

func putNumber(metadata map[string]any, outputKey string, sources []map[string]any, keys ...string) {
	if value, ok := firstNumber(sources, keys...); ok {
		metadata[outputKey] = sanitizeNumber(value)
	}
}

func hasNonEmptyString(payload map[string]any, keys ...string) bool {
	return payloadString(payload, keys...) != ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func cloneMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func payloadHash(payload map[string]any) string {
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(fmt.Sprintf("%v", payload))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func syntheticEventID(payload map[string]any) string {
	return syntheticEventIDPrefix + payloadHash(payload)
}

func stableEntryKey(parts ...string) string {
	key := strings.Join(parts, "\x00")
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func stableUUID(parts ...string) string {
	key := strings.Join(parts, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(key)).String()
}

func sanitizeNumber(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*1_000_000) / 1_000_000
}
