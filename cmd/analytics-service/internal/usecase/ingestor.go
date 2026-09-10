package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type Clock func() time.Time

type Ingestor struct {
	writer         domain.EventWriter
	viewerHashSalt string
	now            Clock
}

func NewIngestor(writer domain.EventWriter, viewerHashSalt string, now Clock) *Ingestor {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Ingestor{writer: writer, viewerHashSalt: viewerHashSalt, now: now}
}

func (i *Ingestor) Ingest(ctx context.Context, event eventbus.Event, metadata domain.KafkaMetadata) error {
	if i.writer == nil {
		return fmt.Errorf("%w: event writer is nil", domain.ErrInvalidEvent)
	}
	if strings.TrimSpace(event.EventID) == "" || strings.TrimSpace(event.EventType) == "" || strings.TrimSpace(event.TenantID) == "" {
		return fmt.Errorf("%w: event_id, event_type and tenant_id are required", domain.ErrInvalidEvent)
	}
	if event.OccurredAt.IsZero() {
		return fmt.Errorf("%w: occurred_at is required", domain.ErrInvalidEvent)
	}

	payloadBytes, err := domain.MarshalPayload(event.Payload)
	if err != nil {
		return fmt.Errorf("%w: marshal payload: %v", domain.ErrInvalidEvent, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return fmt.Errorf("%w: decode payload: %v", domain.ErrInvalidEvent, err)
	}

	now := i.now().UTC()
	hash := sha256.Sum256(payloadBytes)
	storedPayload := payloadBytes
	if isEngagementEvent(event.EventType) {
		redacted := clonePayload(payload)
		redactEngagementPII(redacted)
		storedPayload, err = json.Marshal(redacted)
		if err != nil {
			return fmt.Errorf("%w: redact payload: %v", domain.ErrInvalidEvent, err)
		}
	}
	raw := domain.RawEvent{
		EventID: event.EventID, EventType: event.EventType, EventVersion: event.EventVersion,
		TenantID: event.TenantID, SessionID: firstString(event.SessionID, stringValue(payload, "session_id", "stream_id")),
		RequestID: stringValue(payload, "request_id", "requestId"), CorrelationID: event.CorrelationID,
		Source:     firstString(stringValue(payload, "source"), stringValue(payload, "platform")),
		OccurredAt: event.OccurredAt.UTC(), IngestedAt: now, IngestionVersion: uint64(now.UnixNano()),
		Payload: string(storedPayload), PayloadHash: hex.EncodeToString(hash[:]), Kafka: metadata,
	}
	parsed := domain.AnalyticsEvent{Raw: raw}

	switch {
	case strings.HasPrefix(event.EventType, "stream.session."):
		parsed.Stream = parseStream(raw, payload)
	case isViewerCountEvent(event.EventType):
		parsed.Viewers = parseViewerCount(raw, payload)
	case event.EventType == "livestream.billing.usage.recorded":
		parsed.Usage = parseUsage(raw, payload)
	case strings.Contains(event.EventType, "moderation") || strings.Contains(event.EventType, "moderated"):
		parsed.Moderation = parseModeration(raw, payload)
	case strings.HasPrefix(event.EventType, "ai.") || strings.HasPrefix(event.EventType, "livestream.ai."):
		parsed.AI = parseAI(raw, payload)
	case isEngagementEvent(event.EventType):
		parsed.Engagement = i.parseEngagement(raw, payload)
	}
	return i.writer.WriteEvent(ctx, parsed)
}

func isViewerCountEvent(eventType string) bool {
	eventType = strings.ToLower(strings.TrimSpace(eventType))
	return strings.Contains(eventType, "viewer.count") || strings.Contains(eventType, "viewer_count")
}

func isEngagementEvent(eventType string) bool {
	return strings.Contains(eventType, "chat") || strings.Contains(eventType, "comment") || strings.Contains(eventType, "reply")
}

func clonePayload(payload map[string]any) map[string]any {
	encoded, _ := json.Marshal(payload)
	var clone map[string]any
	_ = json.Unmarshal(encoded, &clone)
	return clone
}

func redactEngagementPII(payload map[string]any) {
	for _, key := range []string{"user_id", "platform_user_id", "user_name", "username", "display_name", "avatar_url", "message", "normalized_text", "text", "content_text"} {
		delete(payload, key)
	}
	for _, value := range payload {
		switch nested := value.(type) {
		case map[string]any:
			redactEngagementPII(nested)
		case []any:
			for _, item := range nested {
				if object, ok := item.(map[string]any); ok {
					redactEngagementPII(object)
				}
			}
		}
	}
}

func parseStream(raw domain.RawEvent, p map[string]any) *domain.StreamEvent {
	return &domain.StreamEvent{
		RawEvent: raw, Status: stringValue(p, "status"), AIHostID: stringValue(p, "ai_host_id", "aiHostId"),
		AIHostConfigID: stringValue(p, "ai_host_config_id", "aiHostConfigId"), Platform: stringValue(p, "platform"),
		PlatformAccountID: stringValue(p, "platform_account_id"), ExternalSessionID: stringValue(p, "external_session_id"),
		ActorID: stringValue(p, "actor_id"), Reason: stringValue(p, "reason"),
		ScheduledStartAt: timeValue(p, "scheduled_start_at"), ActualStartAt: timeValue(p, "actual_start_at"), ActualEndAt: timeValue(p, "actual_end_at"),
	}
}

func (i *Ingestor) parseEngagement(raw domain.RawEvent, p map[string]any) *domain.EngagementEvent {
	viewerID := stringValue(p, "user_id", "platform_user_id")
	metadata, _ := p["metadata"].(map[string]any)
	eventType := firstString(stringValue(metadata, "platform_event_type"), stringValue(p, "event_type"), "chat_message")
	return &domain.EngagementEvent{
		RawEvent: raw, Platform: stringValue(p, "platform"), Source: stringValue(p, "source"), EngagementType: eventType,
		MessageID: stringValue(p, "message_id"), PlatformMessageID: stringValue(p, "platform_message_id"),
		ViewerIDHash: hashViewer(raw.TenantID, viewerID, i.viewerHashSalt), Language: stringValue(p, "language"),
		ProductIDs: stringSlice(p, "product_ids"), LikeCount: uintValue(p, "like_count"), ShareCount: uintValue(p, "share_count"),
		FollowCount: uintValue(p, "follow_count"), GiftValue: intValue(p, "gift_value"),
	}
}

func parseAI(raw domain.RawEvent, p map[string]any) *domain.AIEvent {
	status := "received"
	if strings.HasSuffix(raw.EventType, ".completed") {
		status = "completed"
	} else if strings.HasSuffix(raw.EventType, ".failed") {
		status = "failed"
	} else if strings.HasSuffix(raw.EventType, ".reported") {
		status = "reported"
	}
	return &domain.AIEvent{
		RawEvent: raw, AIJobID: stringValue(p, "ai_job_id", "job_id"), AISessionID: stringValue(p, "ai_session_id"),
		ModelID: stringValue(p, "model_id"), Status: status, ErrorCode: stringValue(p, "error_code"),
		LatencyMS: uintValue(p, "latency_ms", "duration_ms"), InputTokens: uintValue(p, "input_tokens"),
		OutputTokens: uintValue(p, "output_tokens"), GPUSeconds: floatValue(p, "gpu_seconds"),
		StorageBytes: uintValue(p, "storage_bytes"), ArtifactCount: uint32(uintValue(p, "total_artifacts", "artifact_count")),
	}
}

func parseUsage(raw domain.RawEvent, p map[string]any) *domain.UsageEvent {
	metadata := objectValue(p, "metadata")
	costUSD := firstFloat([]map[string]any{metadata, p}, "cost_usd", "costUsd", "total_cost_usd", "totalCostUsd", "billed_cost_usd", "billedCostUsd")
	currency := strings.ToUpper(firstString(stringValue(metadata, "currency"), stringValue(p, "currency"), "USD"))
	return &domain.UsageEvent{
		RawEvent: raw, LedgerEntryID: stringValue(p, "ledger_entry_id"), SourceEventID: stringValue(p, "source_event_id"),
		UsageType: stringValue(p, "usage_type"), Unit: stringValue(p, "unit"), Quantity: floatValue(p, "quantity"),
		BillableQuantity: floatValue(p, "billable_quantity"), CostMicros: microsFromUSD(costUSD), Currency: currency,
		Provider: firstString(stringValue(metadata, "provider"), stringValue(p, "provider")),
		ModelID:  firstString(stringValue(metadata, "model_id", "modelId"), stringValue(p, "model_id", "modelId")),
		AIJobID:  stringValue(p, "ai_job_id"), AISessionID: stringValue(p, "ai_session_id"),
	}
}

func parseViewerCount(raw domain.RawEvent, p map[string]any) *domain.ViewerCountEvent {
	metadata := objectValue(p, "metadata")
	return &domain.ViewerCountEvent{
		RawEvent:    raw,
		Platform:    firstString(stringValue(p, "platform"), stringValue(metadata, "platform")),
		Source:      firstString(stringValue(p, "source"), stringValue(metadata, "source"), "platform"),
		ViewerCount: uintValue(p, "viewer_count", "viewerCount", "concurrent_viewers", "concurrentViewers", "total_viewers", "totalViewers"),
	}
}

func parseModeration(raw domain.RawEvent, p map[string]any) *domain.ModerationEvent {
	return &domain.ModerationEvent{
		RawEvent: raw, ModerationEventID: stringValue(p, "moderation_event_id", "moderationEventId"),
		PolicyID: stringValue(p, "policy_id", "policyId"), Category: stringValue(p, "category"), Severity: stringValue(p, "severity"),
		Action: stringValue(p, "action"), RiskScore: floatValue(p, "risk_score"),
	}
}

func stringValue(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if text, ok := values[key].(string); ok {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

func firstString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func floatValue(values map[string]any, keys ...string) float64 {
	for _, key := range keys {
		switch value := values[key].(type) {
		case float64:
			return value
		case json.Number:
			parsed, _ := value.Float64()
			return parsed
		case string:
			parsed, _ := strconv.ParseFloat(value, 64)
			return parsed
		}
	}
	return 0
}

func firstFloat(values []map[string]any, keys ...string) float64 {
	for _, value := range values {
		if result := floatValue(value, keys...); result != 0 {
			return result
		}
	}
	return 0
}

func microsFromUSD(value float64) int64 {
	if value <= 0 || value > float64(math.MaxInt64)/1_000_000 {
		return 0
	}
	return int64(math.Round(value * 1_000_000))
}

func objectValue(values map[string]any, key string) map[string]any {
	value, _ := values[key].(map[string]any)
	if value == nil {
		return map[string]any{}
	}
	return value
}

func uintValue(values map[string]any, keys ...string) uint64 {
	value := floatValue(values, keys...)
	if value <= 0 {
		return 0
	}
	return uint64(value)
}

func intValue(values map[string]any, keys ...string) int64 { return int64(floatValue(values, keys...)) }

func timeValue(values map[string]any, key string) *time.Time {
	raw := stringValue(values, key)
	if raw == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	parsed = parsed.UTC()
	return &parsed
}

func stringSlice(values map[string]any, key string) []string {
	raw, ok := values[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			out = append(out, strings.TrimSpace(text))
		}
	}
	return out
}

func hashViewer(tenantID, viewerID, salt string) string {
	if viewerID == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(salt + ":" + tenantID + ":" + viewerID))
	return hex.EncodeToString(hash[:])
}
