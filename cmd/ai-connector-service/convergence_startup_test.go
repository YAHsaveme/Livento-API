package main

import (
	"log/slog"
	"os"
	"os/exec"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
)

// The business-convergence retry scan must exist whenever convergence is enabled, with the failure
// supervisor (and its flag) OFF: otherwise a stored record whose business update failed would never be
// retried after the Runtime outbox acks it.
func TestConvergenceScannerExistsWithoutTheSupervisor(t *testing.T) {
	for _, key := range []string{"STREAM_SERVICE_WEBHOOK_SECRET", "AI_EXECUTION_TERMINAL_SECRET"} {
		t.Setenv(key, "unit-test-not-a-credential")
	}
	t.Setenv("AI_EXECUTION_TERMINAL_ENABLED", "true")
	t.Setenv("LIVENTO_FAILURE_SUPERVISOR_ENABLED", "false")
	repo := repository.NewPostgresAIRuntimeControlRepository(nil)
	terminals := repository.NewPostgresTerminalOutcomeRepository(nil)

	t.Setenv("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", "false")
	if c, s := buildTerminalConvergence(terminals, repo, "http://127.0.0.1:9", slog.Default()); c != nil || s != nil {
		t.Fatal("default off must build nothing")
	}
	t.Setenv("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", "true")
	if c, s := buildTerminalConvergence(terminals, repo, "http://127.0.0.1:9", slog.Default()); c == nil || s == nil {
		t.Fatal("enabled convergence must come with its own retry scan, independent of the supervisor")
	}
}

func TestConvergenceRejectsMissingPrerequisite(t *testing.T) {
	if missing := os.Getenv("CONVERGENCE_TEST_MISSING"); missing != "" {
		if missing == "terminal_flag" {
			os.Setenv("AI_EXECUTION_TERMINAL_ENABLED", "false")
		}
		if missing == "stream_secret" {
			os.Unsetenv("STREAM_SERVICE_WEBHOOK_SECRET")
		}
		buildTerminalConvergence(repository.NewPostgresTerminalOutcomeRepository(nil), repository.NewPostgresAIRuntimeControlRepository(nil), "http://127.0.0.1:9", slog.Default())
		return
	}
	for _, missing := range []string{"terminal_flag", "stream_secret"} {
		t.Run(missing, func(t *testing.T) {
			for _, key := range []string{"STREAM_SERVICE_WEBHOOK_SECRET", "AI_EXECUTION_TERMINAL_SECRET"} {
				t.Setenv(key, "unit-test-not-a-credential")
			}
			t.Setenv("AI_EXECUTION_TERMINAL_ENABLED", "true")
			t.Setenv("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", "true")
			t.Setenv("CONVERGENCE_TEST_MISSING", missing)
			cmd := exec.Command(os.Args[0], "-test.run=^TestConvergenceRejectsMissingPrerequisite$")
			out, err := cmd.CombinedOutput()
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 1 {
				t.Fatalf("missing %s must refuse startup, err=%v output=%s", missing, err, out)
			}
		})
	}
}
