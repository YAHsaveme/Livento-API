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

func TestClaimRankOrderDefaultsToLegacyUpdatedAt(t *testing.T) {
	if got := claimRankOrder(false); got != "pc.updated_at DESC, pc.id ASC" {
		t.Fatalf("default order changed: %q", got)
	}
	if got := claimRankOrder(true); got != "pc.created_at ASC, pc.id ASC" {
		t.Fatalf("creation order = %q", got)
	}
}
