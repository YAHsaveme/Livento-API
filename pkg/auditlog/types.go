package auditlog

import (
	"errors"
	"strings"
	"time"
)

const (
	Version = "audit-log-v1"

	ActorTypeUser    = "user"
	ActorTypeService = "service"
	ActorTypeSystem  = "system"

	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	OutcomeDenied  = "denied"
	OutcomeError   = "error"

	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityError    = "error"
	SeverityCritical = "critical"
)

var (
	ErrInvalidEvent = errors.New("invalid audit event")
	ErrInvalidChain = errors.New("invalid audit log hash chain")
	ErrInvalidHMAC  = errors.New("invalid audit log hmac signature")
)

type Event struct {
	ID            string         `json:"id,omitempty"`
	TenantID      string         `json:"tenant_id,omitempty"`
	ActorID       string         `json:"actor_id,omitempty"`
	ActorType     string         `json:"actor_type,omitempty"`
	Action        string         `json:"action"`
	ResourceType  string         `json:"resource_type"`
	ResourceID    string         `json:"resource_id,omitempty"`
	Outcome       string         `json:"outcome"`
	Severity      string         `json:"severity,omitempty"`
	RequestID     string         `json:"request_id,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	SourceIP      string         `json:"source_ip,omitempty"`
	UserAgent     string         `json:"user_agent,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	OccurredAt    time.Time      `json:"occurred_at,omitempty"`
}

type Record struct {
	Version       string         `json:"version"`
	ID            string         `json:"id"`
	Sequence      uint64         `json:"sequence"`
	TenantID      string         `json:"tenant_id,omitempty"`
	ActorID       string         `json:"actor_id,omitempty"`
	ActorType     string         `json:"actor_type"`
	Action        string         `json:"action"`
	ResourceType  string         `json:"resource_type"`
	ResourceID    string         `json:"resource_id,omitempty"`
	Outcome       string         `json:"outcome"`
	Severity      string         `json:"severity"`
	RequestID     string         `json:"request_id,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	SourceIP      string         `json:"source_ip,omitempty"`
	UserAgent     string         `json:"user_agent,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	OccurredAt    time.Time      `json:"occurred_at"`
	WrittenAt     time.Time      `json:"written_at"`
	PreviousHash  string         `json:"previous_hash,omitempty"`
	EntryHash     string         `json:"entry_hash"`
	Signature     string         `json:"signature"`
}

type recordPayload struct {
	Version       string         `json:"version"`
	ID            string         `json:"id"`
	Sequence      uint64         `json:"sequence"`
	TenantID      string         `json:"tenant_id,omitempty"`
	ActorID       string         `json:"actor_id,omitempty"`
	ActorType     string         `json:"actor_type"`
	Action        string         `json:"action"`
	ResourceType  string         `json:"resource_type"`
	ResourceID    string         `json:"resource_id,omitempty"`
	Outcome       string         `json:"outcome"`
	Severity      string         `json:"severity"`
	RequestID     string         `json:"request_id,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	SourceIP      string         `json:"source_ip,omitempty"`
	UserAgent     string         `json:"user_agent,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	OccurredAt    time.Time      `json:"occurred_at"`
	WrittenAt     time.Time      `json:"written_at"`
	PreviousHash  string         `json:"previous_hash,omitempty"`
}

func (e Event) validate() error {
	if strings.TrimSpace(e.Action) == "" {
		return wrapInvalid("action is required")
	}
	if strings.TrimSpace(e.ResourceType) == "" {
		return wrapInvalid("resource_type is required")
	}
	if !validOutcome(e.Outcome) {
		return wrapInvalid("outcome must be success, failure, denied, or error")
	}
	if e.ActorType != "" && !validActorType(e.ActorType) {
		return wrapInvalid("actor_type must be user, service, or system")
	}
	if e.Severity != "" && !validSeverity(e.Severity) {
		return wrapInvalid("severity must be info, warning, error, or critical")
	}
	return nil
}

func wrapInvalid(message string) error {
	return errors.Join(ErrInvalidEvent, errors.New(message))
}

func normalizeEvent(e Event, now time.Time) Event {
	e.ID = strings.TrimSpace(e.ID)
	e.TenantID = strings.TrimSpace(e.TenantID)
	e.ActorID = strings.TrimSpace(e.ActorID)
	e.ActorType = strings.ToLower(strings.TrimSpace(e.ActorType))
	e.Action = normalizeToken(e.Action)
	e.ResourceType = normalizeToken(e.ResourceType)
	e.ResourceID = strings.TrimSpace(e.ResourceID)
	e.Outcome = strings.ToLower(strings.TrimSpace(e.Outcome))
	e.Severity = strings.ToLower(strings.TrimSpace(e.Severity))
	e.RequestID = strings.TrimSpace(e.RequestID)
	e.CorrelationID = strings.TrimSpace(e.CorrelationID)
	e.SessionID = strings.TrimSpace(e.SessionID)
	e.SourceIP = strings.TrimSpace(e.SourceIP)
	e.UserAgent = truncateString(strings.TrimSpace(e.UserAgent), defaultMaxStringLength)
	e.Reason = truncateString(strings.TrimSpace(e.Reason), defaultMaxStringLength)
	if e.ActorType == "" {
		e.ActorType = ActorTypeUser
	}
	if e.Severity == "" {
		e.Severity = severityForOutcome(e.Outcome)
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = now
	} else {
		e.OccurredAt = e.OccurredAt.UTC()
	}
	return e
}

func normalizeToken(value string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), " ", "_")
}

func severityForOutcome(outcome string) string {
	switch outcome {
	case OutcomeError:
		return SeverityError
	case OutcomeDenied, OutcomeFailure:
		return SeverityWarning
	default:
		return SeverityInfo
	}
}

func validActorType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case ActorTypeUser, ActorTypeService, ActorTypeSystem:
		return true
	default:
		return false
	}
}

func validOutcome(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case OutcomeSuccess, OutcomeFailure, OutcomeDenied, OutcomeError:
		return true
	default:
		return false
	}
}

func validSeverity(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case SeverityInfo, SeverityWarning, SeverityError, SeverityCritical:
		return true
	default:
		return false
	}
}
