package domain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

// These wrap ErrInvalidStatusTransition so existing transport mappings answer
// 409 without new cases.
var (
	ErrReadinessEvidenceRequired   = fmt.Errorf("%w: approved merchant preparation for the current runtime generation is required", ErrInvalidStatusTransition)
	ErrStaleRuntimeGeneration      = fmt.Errorf("%w: runtime generation does not match the current execution", ErrInvalidStatusTransition)
	ErrFacebookLiveBindingRequired = fmt.Errorf("%w: a usable Facebook Live binding is required", ErrInvalidStatusTransition)
	ErrFacebookLiveBindingBusy     = fmt.Errorf("%w: Facebook Live binding is being updated; retry", ErrInvalidStatusTransition)
	ErrMediaCapabilityRequired     = fmt.Errorf("%w: viewer broadcast requires media capability", ErrInvalidStatusTransition)
)

// RuntimeReadiness is the server-owned state that decides whether a stream may
// become READY or live (C-SESSION-PREP-001): the stream's catalog preparation
// classification and its single ai_runtime_sessions row, read under the stream
// row lock. No field comes from a client or callback payload.
type RuntimeReadiness struct {
	Platform                 string
	PlatformConnectionID     string
	PlatformAccountID        string
	ExternalSessionID        string
	LiveBindingState         string
	LiveBindingExternalID    string
	LiveBindingConnectionID  string
	LiveBindingPageID        string
	PlatformConnectionUsable bool
	CatalogPreparationMode   string
	RuntimeID                string
	RuntimeStatus            string
	RuntimeSessionID         string
	RuntimeMetadata          map[string]any
	ActualStartAt            *time.Time // locked stream row: nil means the stream never went live
}

// FacebookBindingError verifies the full server-owned binding, including the
// connection's current authority. It does not establish media readiness.
func (r RuntimeReadiness) FacebookBindingError() error {
	if !r.PlatformConnectionUsable {
		return ErrPlatformBindingDenied
	}
	if r.LiveBindingState != "bound" && r.LiveBindingState != "published" {
		return ErrFacebookLiveBindingRequired
	}
	if r.LiveBindingConnectionID != r.PlatformConnectionID || r.LiveBindingPageID != r.PlatformAccountID {
		return ErrPlatformBindingDenied
	}
	if r.LiveBindingExternalID == "" || r.LiveBindingExternalID != r.ExternalSessionID {
		return ErrFacebookLiveBindingRequired
	}
	return nil
}

// Legacy reports a positively legacy-classified session. Any other value,
// including an unknown one, is gated as P0.
func (r RuntimeReadiness) Legacy() bool {
	return r.CatalogPreparationMode == "legacy"
}

// RescueP0 reports a Facebook P0 stream whose Runtime session was marked
// rescue-enabled at start (ai-connector, switch on then). Only such streams get
// the P0 rescue behavior; everything else, including TikTok, is legacy. The
// live switch is deliberately not read: the per-session marker is the one gate.
func (r RuntimeReadiness) RescueP0() bool {
	marked, _ := r.RuntimeMetadata["execution_rescue"].(bool)
	return !r.Legacy() && r.Platform == "facebook" && marked
}

// ExecutionProber is the end-time liveness probe (ai-connector, detached
// Runtime read). It answers alive, dead, unreachable or unknown.
type ExecutionProber interface {
	ProbeExecution(ctx context.Context, tenantID, streamSessionID string) (string, error)
}

// ExecutionLiveness decides, from server-held evidence only, whether a rescue
// execution can still accept commands. dead lifts the owner business-route block.
//   - Row status stopped/failed, or a terminal failed/ended phase recorded for the
//     CURRENT generation: dead.
//   - Unreachable evidence for the current generation, not in the future (server
//     time of this service only), at least grace old: stale. It is never trusted
//     alone: needProbe asks for a fresh end-time probe; unreachable or dead from the
//     probe means dead, alive/unknown/failed probe means alive (fail closed).
//   - No evidence for the current generation: alive, after ONE probe (needProbe)
//     whose purpose is to record evidence; the route stays closed this attempt.
//   - Anything else, including no generation or an unparseable/future timestamp: alive.
func (r RuntimeReadiness) ExecutionLiveness(now time.Time, grace time.Duration, probe string) (dead, needProbe bool) {
	switch r.RuntimeStatus {
	case "stopped", "failed":
		return true, false
	}
	gen := r.RuntimeID
	if gen == "" {
		return false, false
	}
	terminalGen, _ := r.RuntimeMetadata[executioncontract.MetaTerminalGeneration].(string)
	switch r.RuntimeMetadata[executioncontract.MetaTerminalPhase] {
	case "failed", "ended":
		if terminalGen == gen {
			return true, false
		}
	}
	if probe == "dead" {
		return true, false
	}
	since, _ := r.RuntimeMetadata[executioncontract.MetaUnreachableSince].(string)
	sinceGen, _ := r.RuntimeMetadata[executioncontract.MetaUnreachableGeneration].(string)
	if since == "" || sinceGen != gen {
		// No evidence for this generation: one end-time probe records it (and may
		// find a terminal phase); any probe result other than dead stays alive.
		return false, probe == ""
	}
	if grace <= 0 {
		return false, false
	}
	at, err := time.Parse(time.RFC3339, since)
	if err != nil || at.After(now) || now.Sub(at) < grace {
		return false, false
	}
	switch probe {
	case "":
		return false, true
	case "unreachable":
		return true, false
	}
	return false, false
}

// BoundGeneration returns the current execution generation when approved
// merchant preparation is recorded for it.
func (r RuntimeReadiness) BoundGeneration() (string, bool) {
	return executioncontract.BoundGeneration(r.RuntimeID, r.RuntimeStatus, r.RuntimeSessionID, r.RuntimeMetadata)
}

// FacebookP0 reports a Facebook session that is not legacy-classified, the
// only sessions P0-FB-010 media readiness applies to.
func (r RuntimeReadiness) FacebookP0() bool {
	return r.Platform == MediaFacebookPlatform && !r.Legacy()
}

// MediaReadyGeneration returns the current generation when the API-produced
// media readiness (P0-FB-010 D6) is recorded for it.
func (r RuntimeReadiness) MediaReadyGeneration() (string, bool) {
	return executioncontract.MediaReadyGeneration(r.RuntimeID, r.RuntimeStatus, r.RuntimeSessionID, r.RuntimeMetadata)
}

// ReadinessCheck decides a gated transition from the locked current status.
// Returned metadata is recorded on the status event.
type ReadinessCheck func(from StreamStatus, readiness RuntimeReadiness) (map[string]any, error)

type SessionReadiness struct {
	SessionID       string                `json:"session_id"`
	Status          StreamStatus          `json:"status"`
	PreparationMode string                `json:"preparation_mode"`
	DependencyReady bool                  `json:"dependency_ready"`
	Runtime         RuntimeReadinessView  `json:"runtime"`
	Platform        PlatformReadinessView `json:"platform"`
	MediaReady      bool                  `json:"media_ready"`
	ViewerReady     bool                  `json:"viewer_ready"`
	Blockers        []string              `json:"blockers"`
	EvidenceSource  string                `json:"evidence_source"`
}

type RuntimeReadinessView struct {
	Status                  string `json:"status"`
	MerchantBindingVerified bool   `json:"merchant_binding_verified"`
}

type PlatformReadinessView struct {
	Platform         string `json:"platform"`
	LiveBindingState string `json:"live_binding_state,omitempty"`
	LiveBound        bool   `json:"live_bound"`
}

// RuntimeCallback is an authenticated ai-connector runtime notification. It
// names the generation it is about; it is never evidence by itself.
type RuntimeCallback struct {
	Generation  string
	AISessionID string
	LiveKitURL  string
	Reason      string
}

// ErrBusinessConvergenceDisabled: LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED is off.
var ErrBusinessConvergenceDisabled = errors.New("p0 business convergence is disabled")

// TerminalConvergence is the authenticated ai-connector report of one durable terminal record. It is
// never evidence by itself: the usecase re-derives the record id from the locked runtime binding and
// fences the generation.
type TerminalConvergence struct {
	Generation       string
	TerminalRecordID string
	Outcome          string // ENDED | FAILED | CANCELED
	ReasonCode       string
	FailureClass     string
	FirstAIBroadcast bool
	TerminalAt       time.Time
}

// ErrTerminalAlreadyConverged is returned by a convergence readiness check when the row is already at the
// target status. It is not a failure: the caller decides between replay and applying missing evidence.
var ErrTerminalAlreadyConverged = errors.New("terminal already converged")

// TerminalEvidenceApplier is implemented by repositories that can record a terminal record's details on a
// row already at the target status. Under the row lock it re-runs check (which must report
// ErrTerminalAlreadyConverged), returns applied=false when a status event carrying
// patch.Metadata["terminal_record_id"] already exists (an exact replay), and otherwise updates the
// failure/cancellation reason and actual_end_at from patch and appends one status event (from = to).
type TerminalEvidenceApplier interface {
	ApplyTerminalEvidence(ctx context.Context, tenantID, sessionID string, to StreamStatus, patch StatusPatch, check ReadinessCheck) (*StreamSession, bool, error)
}
