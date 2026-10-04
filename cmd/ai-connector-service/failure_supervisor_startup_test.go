package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

func TestSupervisorRejectsMissingActivationPrerequisite(t *testing.T) {
	if missing := os.Getenv("SUPERVISOR_TEST_MISSING"); missing != "" {
		repo := repository.NewPostgresAIRuntimeControlRepository(nil)
		control := usecase.NewAIRuntimeControlUsecase(repo, repo, nil, usecase.AIRuntimeControlOptions{})
		lease := &usecase.LiveCreditLeaseLoop{}
		if missing == "lease" {
			lease = nil
		}
		if missing == "terminal_flag" {
			os.Setenv("AI_EXECUTION_TERMINAL_ENABLED", "false")
		}
		if missing == "terminal_secret" {
			os.Unsetenv("AI_EXECUTION_TERMINAL_SECRET")
		}
		buildFailureSupervisor(context.Background(), repo, control, repository.NewPostgresTerminalOutcomeRepository(nil), nil, lease, "http://127.0.0.1:9", slog.Default())
		return
	}
	for _, missing := range []string{"lease", "terminal_flag", "terminal_secret"} {
		t.Run(missing, func(t *testing.T) {
			for _, key := range []string{"FAILURE_SUPERVISOR_SECRET", "AI_RUNTIME_ADMIN_TOKEN", "STREAM_SERVICE_WEBHOOK_SECRET", "AI_EXECUTION_TERMINAL_SECRET"} {
				t.Setenv(key, "unit-test-not-a-credential")
			}
			t.Setenv("AI_RUNTIME_BASE_URL", "http://127.0.0.1:9")
			t.Setenv("AI_EXECUTION_TERMINAL_ENABLED", "true")
			t.Setenv("LIVENTO_FAILURE_SUPERVISOR_ENABLED", "true")
			t.Setenv("SUPERVISOR_TEST_MISSING", missing)
			cmd := exec.Command(os.Args[0], "-test.run=^TestSupervisorRejectsMissingActivationPrerequisite$")
			out, err := cmd.CombinedOutput()
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 1 {
				t.Fatalf("missing %s must refuse startup, err=%v output=%s", missing, err, out)
			}
		})
	}
}
