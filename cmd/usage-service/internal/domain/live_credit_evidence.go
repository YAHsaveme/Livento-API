package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// C-USAGE-EVIDENCE-001 envelope validation for the Live Credit intake (P0-FB-018 D2).
// Pure: ids are recomputed with the contract's length-prefixed SHA-256 so a forged or
// mis-addressed row can never become billable.

const (
	LiveCreditEvidenceSchema = "p0.usage_evidence.v1"
	LiveCreditEventType      = "ai.execution.usage_evidence"
	maxLiveCreditField       = 255
)

var (
	liveCreditUUID     = regexp.MustCompile(`^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`)
	liveCreditIDFormat = regexp.MustCompile(`^u[ie]:[0-9a-f]{64}$`)
)

// lengthPrefixed is L(v) = "<utf8-byte-length>:<v>" concatenated, as Go StartCommandID and Python
// length_prefixed.
func lengthPrefixed(values ...string) []byte {
	var b strings.Builder
	for _, v := range values {
		b.WriteString(strconv.Itoa(len(v)))
		b.WriteByte(':')
		b.WriteString(v)
	}
	return []byte(b.String())
}

func hashID(prefix string, values ...string) string {
	sum := sha256.Sum256(lengthPrefixed(values...))
	return prefix + hex.EncodeToString(sum[:])
}

func (i LiveCreditIdentity) values() []string {
	return []string{i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation}
}

func LiveCreditIntervalID(id LiveCreditIdentity, intervalKind, openingRef string) string {
	return hashID("ui:", append(id.values(), intervalKind, openingRef)...)
}

func LiveCreditEventID(id LiveCreditIdentity, kind, intervalID string) string {
	return hashID("ue:", append(id.values(), kind, intervalID)...)
}

// ParsedLiveCreditEvidence is a row that passed validation (not yet bound or deduplicated).
type ParsedLiveCreditEvidence struct {
	Identity LiveCreditIdentity
	Evidence LiveCreditEvidence
}

type usageEnvelope struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	TenantID  string `json:"tenant_id"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		Schema   string `json:"schema"`
		Identity struct {
			TenantID          string `json:"tenant_id"`
			BusinessSessionID string `json:"business_session_id"`
			RuntimeSessionID  string `json:"runtime_session_id"`
			Generation        string `json:"generation"`
		} `json:"identity"`
		UsageSequence     int64  `json:"usage_sequence"`
		ExecutionSequence *int64 `json:"execution_sequence"`
		Kind              string `json:"kind"`
		OccurredAt        string `json:"occurred_at"`
		Interval          struct {
			IntervalID   string `json:"interval_id"`
			IntervalKind string `json:"interval_kind"`
			Boundary     string `json:"boundary"`
		} `json:"interval"`
		ReasonCode   string `json:"reason_code"`
		CommandID    string `json:"command_id"`
		HealthSource string `json:"health_source"`
		Media        struct {
			MediaEvidenceID string `json:"media_evidence_id"`
		} `json:"media"`
	} `json:"payload"`
}

// ParseLiveCreditEvidence validates a stored webhook_events row. rowTenantID and rowEventID are the
// row's own (trusted) columns. A non-empty reason means the row is invalid and never billed.
func ParseLiveCreditEvidence(rowTenantID, rowEventID string, raw []byte) (ParsedLiveCreditEvidence, string) {
	var env usageEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return ParsedLiveCreditEvidence{}, "malformed_envelope"
	}
	p := env.Payload
	id := LiveCreditIdentity{
		TenantID: p.Identity.TenantID, BusinessSessionID: p.Identity.BusinessSessionID,
		RuntimeSessionID: p.Identity.RuntimeSessionID, Generation: p.Identity.Generation,
	}
	invalid := func(reason string) (ParsedLiveCreditEvidence, string) { return ParsedLiveCreditEvidence{}, reason }
	switch {
	case env.EventType != LiveCreditEventType:
		return invalid("event_type_mismatch")
	case p.Schema != LiveCreditEvidenceSchema:
		return invalid("schema_mismatch")
	case !liveCreditUUID.MatchString(id.TenantID):
		return invalid("identity_tenant_not_uuid")
	case !strings.EqualFold(env.TenantID, id.TenantID) || !strings.EqualFold(rowTenantID, id.TenantID):
		return invalid("tenant_mismatch")
	case env.EventID != rowEventID:
		return invalid("event_id_mismatch")
	case p.UsageSequence <= 0:
		return invalid("usage_sequence_invalid")
	}
	for _, v := range append(id.values(), p.Interval.IntervalID, p.ReasonCode, p.HealthSource, p.Media.MediaEvidenceID, p.CommandID) {
		if len(v) > maxLiveCreditField {
			return invalid("field_too_long")
		}
	}
	// The intake columns are narrower than the envelope fields: reject what cannot be stored, so a
	// signature-valid row can never fail the insert (health_source VARCHAR(16), reason_code VARCHAR(64)).
	if len(p.ReasonCode) > 64 {
		return invalid("reason_code_too_long")
	}
	if p.HealthSource != "" && p.HealthSource != "runtime" && p.HealthSource != "media" {
		return invalid("health_source_invalid")
	}
	if id.BusinessSessionID == "" || id.RuntimeSessionID == "" || id.Generation == "" {
		return invalid("identity_incomplete")
	}
	occurred, err1 := time.Parse(time.RFC3339Nano, p.OccurredAt)
	stamped, err2 := time.Parse(time.RFC3339Nano, env.Timestamp)
	if err1 != nil || err2 != nil || !occurred.Equal(stamped) {
		return invalid("occurred_at_mismatch")
	}

	opening, recompute, reason := openingRef(p.Kind, p.Interval.IntervalKind, p.Interval.Boundary, p.ExecutionSequence, p.CommandID)
	if reason != "" {
		return invalid(reason)
	}
	if recompute {
		if p.Interval.IntervalID != LiveCreditIntervalID(id, p.Interval.IntervalKind, opening) {
			return invalid("interval_id_mismatch")
		}
	} else if !liveCreditIDFormat.MatchString(p.Interval.IntervalID) || !strings.HasPrefix(p.Interval.IntervalID, "ui:") {
		// unusable_ended repeats its start's id, but the opening_ref (the start's execution
		// sequence) is not on the end row. It is bound to its start at settlement.
		return invalid("interval_id_malformed")
	}
	if p.Kind == LiveCreditKindFirstBroadcast && p.Media.MediaEvidenceID == "" {
		return invalid("media_evidence_id_missing")
	}
	if p.Kind == LiveCreditKindUnusableStart || p.Kind == LiveCreditKindUnusableEnd {
		if p.HealthSource != "runtime" && p.HealthSource != "media" {
			return invalid("health_source_invalid")
		}
	}
	if env.EventID != LiveCreditEventID(id, p.Kind, p.Interval.IntervalID) {
		return invalid("event_id_forged")
	}
	id.TenantID = strings.ToLower(id.TenantID) // ids were verified over the original text above
	return ParsedLiveCreditEvidence{Identity: id, Evidence: LiveCreditEvidence{
		Kind: p.Kind, IntervalKind: p.Interval.IntervalKind, IntervalID: p.Interval.IntervalID,
		Boundary: p.Interval.Boundary, UsageSequence: p.UsageSequence, OccurredAt: occurred.UTC(),
		HealthSource: p.HealthSource, ReasonCode: p.ReasonCode, MediaEvidenceID: p.Media.MediaEvidenceID,
	}}, ""
}

// openingRef checks the kind/interval/boundary triple and returns the interval's opening_ref.
// recompute is false when the id cannot be recomputed from the row (unusable_ended).
func openingRef(kind, intervalKind, boundary string, execSeq *int64, commandID string) (string, bool, string) {
	bad := "kind_interval_mismatch"
	switch kind {
	case LiveCreditKindFirstBroadcast:
		if intervalKind == "ai_live" && boundary == "start" {
			return "", true, ""
		}
	case LiveCreditKindPhaseChanged:
		switch intervalKind {
		case "phase:warming", "phase:selling", "phase:closing", LiveCreditPhaseEnding:
			if boundary == "start" {
				return "", true, ""
			}
		}
	case LiveCreditKindTerminal:
		if intervalKind == "terminal" && boundary == "point" {
			return "", true, ""
		}
	case LiveCreditKindUnusableStart:
		if intervalKind == "unusable" && boundary == "start" {
			if execSeq == nil {
				return "", false, "execution_sequence_missing"
			}
			return strconv.FormatInt(*execSeq, 10), true, ""
		}
	case LiveCreditKindUnusableEnd:
		if intervalKind == "unusable" && boundary == "end" {
			return "", false, ""
		}
	case LiveCreditKindHoldStart, LiveCreditKindHoldEnd:
		wantBoundary := "start"
		if kind == LiveCreditKindHoldEnd {
			wantBoundary = "end"
		}
		if intervalKind == "hold" && boundary == wantBoundary {
			if commandID == "" {
				return "", false, "command_id_missing"
			}
			return commandID, true, ""
		}
	default:
		return "", false, "unsupported_kind"
	}
	return "", false, bad
}

// LiveCreditKey derives a deterministic idempotency key: prefix + hex(SHA-256(L(v1) L(v2) ...)).
func LiveCreditKey(prefix string, values ...string) string { return hashID(prefix, values...) }
