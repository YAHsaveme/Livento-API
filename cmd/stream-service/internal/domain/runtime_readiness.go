package domain

import (
	"fmt"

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

// BoundGeneration returns the current execution generation when approved
// merchant preparation is recorded for it.
func (r RuntimeReadiness) BoundGeneration() (string, bool) {
	return executioncontract.BoundGeneration(r.RuntimeID, r.RuntimeStatus, r.RuntimeSessionID, r.RuntimeMetadata)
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
