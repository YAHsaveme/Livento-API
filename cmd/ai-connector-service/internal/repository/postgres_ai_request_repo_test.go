package repository

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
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

// The terminal statuses are spelled out in two places that can silently
// diverge: the claim path, which decides whether a redelivery may re-acquire an
// identity, and the database CHECK constraint, which has to permit the value.
// The SQL write fence names the same set as a literal. They drifted once
// already, which let an exhausted identity be delivered again on redelivery.
func TestAIRequestTerminalStatusesAgreeAcrossRepositoryAndMigration(t *testing.T) {
	contents, err := testsource.ReadGroup("postgres_ai_request_repo.go")
	if err != nil {
		t.Fatalf("read repository source: %v", err)
	}
	source := string(contents)

	// The claim path must treat every fenced terminal status as terminal.
	fence := readStatusList(t, source, "status NOT IN (", ")")
	terminal := readStatusList(t, source, "existing.Status ==", "{")
	allowed := readStatusList(t, readLatestStatusMigration(t), "ai_requests_status_check CHECK", ")")

	for _, status := range fence {
		if !slices.Contains(terminal, status) {
			t.Errorf("claim path does not treat fenced terminal status %q as terminal", status)
		}
		if !slices.Contains(allowed, status) {
			t.Errorf("database CHECK rejects fenced terminal status %q", status)
		}
	}
	if !slices.Contains(terminal, string(domain.AIRequestStatusNonDeliverable)) {
		t.Error("claim path does not treat a non_deliverable identity as terminal")
	}
}

// readStatusList returns the snake_case status names between an opening marker
// and its closing delimiter, reading both the SQL literals and the Go constants
// that name them.
func readStatusList(t *testing.T, source, marker, closing string) []string {
	t.Helper()
	_, region, ok := strings.Cut(source, marker)
	if !ok {
		t.Fatalf("no %q in the source under test", marker)
	}
	region, _, ok = strings.Cut(region, closing)
	if !ok {
		t.Fatalf("unterminated %q clause", marker)
	}

	statuses := map[string]bool{}
	for _, match := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(region, -1) {
		statuses[match[1]] = true
	}
	for _, match := range regexp.MustCompile(`domain\.AIRequestStatus([A-Za-z]+)`).FindAllStringSubmatch(region, -1) {
		statuses[camelToSnake(match[1])] = true
	}
	list := make([]string, 0, len(statuses))
	for status := range statuses {
		list = append(list, status)
	}
	slices.Sort(list)
	return list
}

func camelToSnake(value string) string {
	var out strings.Builder
	for index, r := range value {
		if r >= 'A' && r <= 'Z' {
			if index > 0 {
				out.WriteByte('_')
			}
			out.WriteRune(r + 32)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// readLatestStatusMigration returns the last migration that redefines the
// status constraint, which is the definition a fresh database ends up with.
func readLatestStatusMigration(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "..", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	latest := ""
	// os.ReadDir returns entries sorted by filename, so the last match wins.
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(contents), "ai_requests_status_check") {
			latest = string(contents)
		}
	}
	if latest == "" {
		t.Fatal("no migration defines the ai_requests status check")
	}
	return latest
}
