package repository

import (
	"context"
	"testing"
)

// Uses the existing local Postgres harness when its opt-in URLs are provided.
func TestAvatarCatalogPostgresSeedsAndListsVisibleRows(t *testing.T) {
	db := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 1)
	repo := NewPostgresAIRuntimeControlRepository(db)
	rows, err := repo.ListVisibleAvatarCatalog(context.Background(), "00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, row := range rows {
		found[row.Slug] = row.Kind == "lemonslice_agent" && row.SuggestedVoiceID != "" && row.MinPlanCode == "" && row.Eligible && row.OwnerTenantID == ""
	}
	if !found["nhat-anh"] || !found["nu-mac-dinh"] {
		t.Fatalf("seeded active catalog rows missing or malformed: %#v", rows)
	}
}
