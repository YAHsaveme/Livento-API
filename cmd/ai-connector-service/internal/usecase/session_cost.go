package usecase

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// forbiddenCostKeys must never appear in a cost event: the Runtime reports measured quantities only, prices live in
// the API (BR-PRICING-001/002), and nothing here may look like a credit or wallet movement.
var forbiddenCostKeys = []string{"cost_usd", "cost", "price", "amount", "amount_usd", "billable_quantity", "credit", "credits", "wallet", "balance"}

func rejectCost(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrSessionCostRejected, fmt.Sprintf(format, args...))
}

// ParseSessionCostEvent validates an ai.cost.reported envelope without touching storage. Every rule the table CHECKs
// enforce is repeated here so a malformed event is rejected for good instead of failing the insert and being retried.
func ParseSessionCostEvent(event domain.AIWebhookEvent) (domain.SessionCostEvent, error) {
	var out domain.SessionCostEvent
	tenant, err := canonicalUUID(event.TenantID)
	if err != nil {
		return out, rejectCost("tenant_id is not a canonical uuid")
	}
	stream, err := canonicalUUID(event.StreamID)
	if err != nil {
		return out, rejectCost("stream_id is not a canonical uuid")
	}
	runtime := strings.TrimSpace(event.AISessionID)
	p := event.Payload
	for _, key := range forbiddenCostKeys {
		if _, present := p[key]; present {
			return out, rejectCost("payload carries forbidden key %q", key)
		}
	}
	if schema, _ := p["schema"].(string); schema != domain.CostSchemaV1 {
		return out, rejectCost("unsupported schema")
	}
	str := func(key string, max int, required bool) (string, error) {
		v, _ := p[key].(string)
		v = strings.TrimSpace(v)
		if (required && v == "") || len(v) > max {
			return "", rejectCost("%s missing or too long", key)
		}
		return v, nil
	}
	out = domain.SessionCostEvent{TenantID: tenant, StreamID: stream, RuntimeSessionID: runtime, EventID: strings.TrimSpace(event.EventID)}
	if out.Generation, err = str("generation", 255, true); err != nil {
		return out, err
	}
	if out.CostKind, err = str("cost_kind", 8, true); err != nil {
		return out, err
	}
	if out.CostKey, err = str("cost_key", 255, true); err != nil {
		return out, err
	}
	if out.Provider, err = str("provider", 60, false); err != nil {
		return out, err
	}
	if out.Model, err = str("model", 120, false); err != nil {
		return out, err
	}
	if out.UsageSource, err = str("usage_source", 12, true); err != nil {
		return out, err
	}
	if runtime == "" || len(runtime) > 255 || out.EventID == "" || len(out.EventID) > 255 {
		return out, rejectCost("runtime session id or event id missing or too long")
	}
	switch out.UsageSource {
	case "provider", "measured", "derived", "unknown":
	default:
		return out, rejectCost("unknown usage_source")
	}
	if out.OccurredAt, err = time.Parse(time.RFC3339Nano, fmt.Sprint(p["occurred_at"])); err != nil {
		return out, rejectCost("occurred_at is not RFC3339")
	}
	out.OccurredAt = out.OccurredAt.UTC()
	for key, dst := range map[string]**int64{"input_tokens": &out.InputTokens, "output_tokens": &out.OutputTokens, "characters": &out.Characters, "audio_ms": &out.AudioMS} {
		if *dst, err = costInt(p, key); err != nil {
			return out, err
		}
	}
	if v, present := p["seconds"]; present && v != nil {
		f, ok := v.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1e8 {
			return out, rejectCost("seconds must be a finite number between 0 and 1e8")
		}
		f = math.Round(f*1000) / 1000
		out.Seconds = &f
	}
	if err := checkCostShape(out); err != nil {
		return out, err
	}
	out.ContentHash = costContentHash(out)
	return out, nil
}

// checkCostShape mirrors the CHECK constraints of session_cost_events.
func checkCostShape(e domain.SessionCostEvent) error {
	tokens := e.InputTokens != nil || e.OutputTokens != nil
	switch e.CostKind {
	case domain.CostKindLLM:
		if (e.InputTokens == nil) != (e.OutputTokens == nil) {
			return rejectCost("LLM tokens come in pairs")
		}
		// Only a provider can vouch for token counts; without them the quantity is unknown, never measured or zero.
		if tokens != (e.UsageSource == "provider") || (!tokens && e.UsageSource != "unknown") {
			return rejectCost("LLM usage_source must be provider with tokens, unknown without")
		}
	case domain.CostKindTTS, domain.CostKindAvatar, domain.CostKindLiveKit:
		if tokens || e.UsageSource == "unknown" {
			return rejectCost("tokens and unknown usage are LLM only")
		}
	default:
		return rejectCost("unknown cost_kind")
	}
	if e.CostKind == domain.CostKindTTS {
		if e.Characters == nil && e.AudioMS == nil {
			return rejectCost("TTS needs characters or audio_ms")
		}
	} else if e.Characters != nil || e.AudioMS != nil {
		return rejectCost("characters and audio_ms are TTS only")
	}
	if (e.CostKind == domain.CostKindAvatar || e.CostKind == domain.CostKindLiveKit) != (e.Seconds != nil) {
		return rejectCost("seconds belong to AVATAR and LIVEKIT only, and are required there")
	}
	return nil
}

func costInt(p map[string]any, key string) (*int64, error) {
	v, present := p[key]
	if !present || v == nil {
		return nil, nil
	}
	f, ok := v.(float64)
	if !ok || f < 0 || f > 9e15 || f != math.Trunc(f) {
		return nil, rejectCost("%s must be a non-negative integer", key)
	}
	n := int64(f)
	return &n, nil
}

func canonicalUUID(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := uuid.Parse(raw)
	if err != nil || u.String() != strings.ToLower(raw) {
		return "", fmt.Errorf("not a canonical uuid")
	}
	return u.String(), nil
}

// costContentHash is stable over the measured content only (not the envelope timestamp or signature), so a resend with
// a fresh envelope is a replay, while a different quantity under the same key is a conflict.
func costContentHash(e domain.SessionCostEvent) string {
	n := func(v *int64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprint(*v)
	}
	sec := "-"
	if e.Seconds != nil {
		sec = fmt.Sprintf("%.3f", *e.Seconds)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{e.CostKind, e.CostKey, e.Provider, e.Model, e.UsageSource,
		n(e.InputTokens), n(e.OutputTokens), n(e.Characters), n(e.AudioMS), sec, e.OccurredAt.Format(time.RFC3339Nano)}, "\x1f")))
	return hex.EncodeToString(sum[:])
}
