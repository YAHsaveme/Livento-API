package repository

import "testing"

func TestClaimsPerProductCapAllowsGuidedFields(t *testing.T) {
	if got := clampLimit(40, defaultAIContextClaimsPerProduct, maxAIContextClaimsPerProduct); got != 40 {
		t.Fatalf("claims limit 40 was clamped to %d", got)
	}
	if got := clampLimit(500, defaultAIContextClaimsPerProduct, maxAIContextClaimsPerProduct); got != 60 {
		t.Fatalf("claims limit must be bounded at 60, got %d", got)
	}
}
