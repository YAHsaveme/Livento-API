package usecase

import (
	"slices"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

// M7.3: ai.cost.reported is evidence for the admin cost view, never billing. Even if one reached this normalizer it
// must create no billing_usage_* row, whatever quantity keys its payload carries.
func TestCostReportedEventNeverBecomesBillingUsage(t *testing.T) {
	const costEvent = "ai.cost.reported"
	if domain.IsSupportedUsageSourceEvent(costEvent) || slices.Contains(domain.DefaultUsageTopics(), costEvent) {
		t.Fatal("ai.cost.reported must not be a billing usage source or consumer topic")
	}
	payload := map[string]any{"ai_event_type": costEvent, "payload": map[string]any{
		"cost_kind": "TTS", "tts_characters": 5000, "characters": 5000, "gpu_seconds": 90, "audio_duration_ms": 90000,
		"input_tokens": 1000, "output_tokens": 500, "rtc_participant_seconds": 600, "cost_usd": 1.5,
	}}
	for _, eventType := range []string{costEvent, ""} {
		event, entries, result, err := NormalizeUsageEvent(eventbus.Event{EventID: "uk:1", EventType: eventType, TenantID: "11111111-1111-4111-8111-111111111111", Payload: payload}, time.Now())
		if err != nil || len(entries) != 0 || event.ID != "" || result == nil || !result.Skipped || result.SkipReason != "unsupported_event_type" {
			t.Fatalf("event type %q: entries=%d result=%+v err=%v", eventType, len(entries), result, err)
		}
	}
}
