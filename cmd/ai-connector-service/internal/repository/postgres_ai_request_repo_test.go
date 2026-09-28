package repository

import (
	"strings"
	"testing"

	"github.com/livento/livento/pkg/testsource"
)

func TestAIRequestWritesAreFencedAgainstTerminalOutcomes(t *testing.T) {
	contents, err := testsource.ReadGroup("postgres_ai_request_repo.go")
	if err != nil {
		t.Fatalf("read repository source: %v", err)
	}
	source := string(contents)

	// A stale worker must not overwrite a newer claim or outcome. Every
	// terminal write carries the same fence, and the release path only
	// touches a claim that is still in progress.
	for _, required := range []string{
		"AND status NOT IN ('completed', 'skipped', 'non_deliverable')",
		"AND status = 'processing'",
		"resolveAIRequestWriteError",
		"domain.ErrAIRequestStaleClaim",
		"domain.ErrAIRequestNotFound",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("AI request repository missing %q", required)
		}
	}

	if got := strings.Count(source, "AND status NOT IN ('completed', 'skipped', 'non_deliverable')"); got != 2 {
		t.Fatalf("terminal fence count = %d, want it on both complete and fail", got)
	}
}
