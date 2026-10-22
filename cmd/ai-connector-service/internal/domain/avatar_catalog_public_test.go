package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// The merchant projection never carries the provider reference, kind, status or plan internals (admin avatar management
// shows provider_ref to platform administrators only).
func TestAvatarCatalogPublicJSONHasNoProviderFields(t *testing.T) {
	row := &AvatarCatalog{ID: "id", Slug: "s", DisplayName: "N", ProviderRef: "agent_0123456789abcdef", Kind: "lemonslice_agent", Status: "active", Eligible: true}
	raw, err := json.Marshal(row.Public())
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"provider_ref", "kind", "status", "agent_0123456789abcdef", "min_plan"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("merchant JSON leaks %q: %s", banned, raw)
		}
	}
}
