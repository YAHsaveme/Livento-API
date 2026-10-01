package executioncontract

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
