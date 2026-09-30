package domain

import (
	"fmt"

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

// RuntimeCallback is an authenticated ai-connector runtime notification. It
// names the generation it is about; it is never evidence by itself.
type RuntimeCallback struct {
	Generation  string
	AISessionID string
	LiveKitURL  string
	Reason      string
}
