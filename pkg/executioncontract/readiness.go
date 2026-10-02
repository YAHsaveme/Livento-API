package executioncontract

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// MerchantBindingKey names the ai_runtime_sessions metadata entry in which
// ai-connector records a receipt-verified approved merchant binding for one
// execution generation (C-SESSION-PREP-001). Only server code writes it.
const MerchantBindingKey = "merchant_binding"

// BoundGeneration returns the P0 execution generation that approved merchant
// preparation has been bound to. Evidence exists only for an active runtime
// row whose generation is its own row ID and whose recorded binding names the
// same generation and Runtime session. Anything else is not readiness evidence.
func BoundGeneration(rowID, status, runtimeSessionID string, metadata map[string]any) (string, bool) {
	binding, _ := metadata[MerchantBindingKey].(map[string]any)
	generation, _ := metadata["execution_generation"].(string)
	ok := rowID != "" && runtimeSessionID != "" && status == "active" &&
		metadata["execution_contract"] == Version && generation == rowID &&
		binding != nil && binding["generation"] == rowID && binding["runtime_session_id"] == runtimeSessionID
	if !ok {
		return "", false
	}
	return generation, true
}

// MediaReadinessKey names the ai_runtime_sessions metadata entry in which
// ai-connector records the API-produced media readiness once the Runtime has
// applied its runtime_ready evidence (P0-FB-010 D6). Only server code writes it.
const MediaReadinessKey = "media_readiness"

// MediaReadyGeneration returns the generation for which media readiness was
// recorded, under the same active-row rules as BoundGeneration. Any other
// state, including a record for a superseded generation, is not evidence.
func MediaReadyGeneration(rowID, status, runtimeSessionID string, metadata map[string]any) (string, bool) {
	generation, ok := BoundGeneration(rowID, status, runtimeSessionID, metadata)
	if !ok {
		return "", false
	}
	media, _ := metadata[MediaReadinessKey].(map[string]any)
	if media == nil || media["generation"] != generation || media["runtime_session_id"] != runtimeSessionID {
		return "", false
	}
	if id, _ := media["readiness_id"].(string); id == "" {
		return "", false
	}
	return generation, true
}

func lengthPrefixedHash(prefix string, values ...string) string {
	var input strings.Builder
	for _, value := range values {
		fmt.Fprintf(&input, "%d:%s", len(value), value)
	}
	return fmt.Sprintf("%s:%x", prefix, sha256.Sum256([]byte(input.String())))
}

// MediaReadinessID is the D1 readiness_id, length-prefixed like StartCommandID.
func MediaReadinessID(i Identity, egressID, destinationID string) string {
	return lengthPrefixedHash("mr", i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation, egressID, destinationID)
}

// MediaEvidenceID is the D2 media_evidence_id for the opening utterance.
func MediaEvidenceID(i Identity, egressID, openingTurnID, mediaUtteranceID string) string {
	return lengthPrefixedHash("me", i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation, egressID, openingTurnID, mediaUtteranceID)
}
