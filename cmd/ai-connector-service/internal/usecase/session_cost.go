package usecase

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// forbiddenCostKeys must never appear in a cost event: the Runtime reports measured quantities only, prices live in
// the API (BR-PRICING-001/002), and nothing here may look like a credit or wallet movement.
var forbiddenCostKeys = []string{"cost_usd", "cost", "price", "amount", "amount_usd", "billable_quantity", "credit", "credits", "wallet", "balance"}

// Payload contract of Runtime ec45d4c (usage_evidence/envelope.py COST_FIELDS): common keys plus the keys of the kind.
// Any other key is rejected, so nothing unreviewed can ride along.
var commonCostKeys = []string{"schema", "cost_kind", "cost_key", "generation", "provider", "model", "usage_source", "occurred_at", "producer_id"}
var kindCostKeys = map[string][]string{
	domain.CostKindLLM:     {"input_tokens", "output_tokens"},
	domain.CostKindTTS:     {"characters", "audio_ms", "synth_ms"},
	domain.CostKindAvatar:  {"seconds", "window", "provider_session_id"},
	domain.CostKindLiveKit: {"seconds"},
}

func costKeyAllowed(kind, key string) bool {
	return slices.Contains(commonCostKeys, key) || slices.Contains(kindCostKeys[kind], key)
}

// lengthPrefixed is byte-for-byte the Runtime's length_prefixed (usage_evidence/envelope.py): decimal UTF-8 byte length,
// ':', the bytes, for every value.
func lengthPrefixed(values ...string) []byte {
	var b []byte
	for _, v := range values {
		b = append(b, strconv.Itoa(len(v))...)
		b = append(b, ':')
		b = append(b, v...)
	}
	return b
}

// CostEventID is the Runtime's cost_event_id: "uk:" + sha256(length_prefixed(tenant, business session, runtime session,
// generation, cost kind, cost key)).
func CostEventID(tenant, stream, runtime, generation, kind, key string) string {
	sum := sha256.Sum256(lengthPrefixed(tenant, stream, runtime, generation, kind, key))
	return "uk:" + hex.EncodeToString(sum[:])
}

var allowedCostEnvelopeKeys = map[string]bool{"event_id": true, "event_type": true, "event_version": true, "tenant_id": true,
	"stream_id": true, "ai_session_id": true, "ai_job_id": true, "request_id": true, "timestamp": true, "payload": true}

// checkCostBody rejects what a map decode would silently collapse: a repeated JSON key at any depth (last-wins would let
// two different bodies carry the same parsed event) and an undeclared envelope key.
func checkCostBody(body []byte, envelope map[string]any) error {
	for k := range envelope {
		if !allowedCostEnvelopeKeys[k] {
			return fmt.Errorf("%w: undeclared envelope key", domain.ErrAIWebhookInvalid)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		if d == '[' {
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		}
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := kt.(string)
			if seen[key] {
				return fmt.Errorf("%w: repeated JSON key", domain.ErrAIWebhookInvalid)
			}
			seen[key] = true
			if err := walk(); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	if err := walk(); err != nil {
		if errors.Is(err, domain.ErrAIWebhookInvalid) {
			return err
		}
		return fmt.Errorf("%w: invalid json", domain.ErrAIWebhookInvalid)
	}
	return nil
}

// checkCostWindow: an AVATAR event always carries window.started_at and window.ended_at (RFC3339, started <= ended);
// anything missing, empty, partial or not a timestamp is rejected. Other kinds carry no window at all.
func checkCostWindow(kind string, w any) error {
	if kind != domain.CostKindAvatar {
		if w != nil {
			return rejectCost("window belongs to AVATAR only")
		}
		return nil
	}
	m, ok := w.(map[string]any)
	if !ok || len(m) != 2 {
		return rejectCost("AVATAR needs window with started_at and ended_at")
	}
	var at [2]time.Time
	for i, k := range []string{"started_at", "ended_at"} {
		raw, ok := m[k].(string)
		if !ok || raw == "" {
			return rejectCost("window.%s missing or empty", k)
		}
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return rejectCost("window.%s is not RFC3339", k)
		}
		at[i] = t
	}
	if at[1].Before(at[0]) {
		return rejectCost("window ends before it starts")
	}
	return nil
}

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
	kind, _ := p["cost_kind"].(string)
	for key := range p {
		if !costKeyAllowed(kind, key) {
			return out, rejectCost("payload carries undeclared key %q", key)
		}
	}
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
	if err := checkCostWindow(out.CostKind, p["window"]); err != nil {
		return out, err
	}
	// The id is derived, never trusted: a wrong id cannot be replayed or conflict-checked meaningfully.
	if want := CostEventID(out.TenantID, out.StreamID, out.RuntimeSessionID, out.Generation, out.CostKind, out.CostKey); out.EventID != want {
		return out, rejectCost("event_id does not match the execution identity and cost key")
	}
	// Hash of the whole canonical payload (sorted keys, no ambiguity), so changing any byte of any field is a conflict.
	canonical, err := json.Marshal(p)
	if err != nil {
		return out, rejectCost("payload is not canonicalizable")
	}
	sum := sha256.Sum256(canonical)
	out.ContentHash = hex.EncodeToString(sum[:])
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
	if err != nil || u.String() != raw {
		return "", fmt.Errorf("not a canonical uuid")
	}
	return u.String(), nil
}
