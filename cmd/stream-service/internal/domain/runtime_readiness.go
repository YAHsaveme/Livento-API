package domain

import (
	"context"
	"fmt"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

// Both wrap ErrInvalidStatusTransition so existing transport mappings answer
// 409 without new cases.
var (
	ErrReadinessEvidenceRequired = fmt.Errorf("%w: approved merchant preparation for the current runtime generation is required", ErrInvalidStatusTransition)
	ErrStaleRuntimeGeneration    = fmt.Errorf("%w: runtime generation does not match the current execution", ErrInvalidStatusTransition)
)

// RuntimeReadiness is the server-owned state that decides whether a stream may
// become READY or live (C-SESSION-PREP-001): the stream's catalog preparation
// classification and its single ai_runtime_sessions row, read under the stream
// row lock. No field comes from a client or callback payload.
type RuntimeReadiness struct {
	CatalogPreparationMode string
	Platform               string
	RuntimeID              string
	RuntimeStatus          string
	RuntimeSessionID       string
	RuntimeMetadata        map[string]any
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

// ReadinessCheck decides a gated transition from the locked current status.
// Returned metadata is recorded on the status event.
type ReadinessCheck func(from StreamStatus, readiness RuntimeReadiness) (map[string]any, error)

// RuntimeCallback is an authenticated ai-connector runtime notification. It
// names the generation it is about; it is never evidence by itself.
type RuntimeCallback struct {
	Generation  string
	AISessionID string
	LiveKitURL  string
	Reason      string
}
