package main

import (
	"context"
	"log/slog"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

// The supervisor is wired through interface assertions at startup (it must refuse to start
// rather than silently run without a port), so the concrete types must satisfy them.
func TestFailureSupervisorWiringTypesSatisfyThePorts(t *testing.T) {
	repo := repository.NewPostgresAIRuntimeControlRepository(nil)
	if _, ok := any(repo).(usecase.SupervisorSessions); !ok {
		t.Fatal("the runtime-session repository must satisfy usecase.SupervisorSessions")
	}
	if _, ok := any(repository.NewPostgresTerminalOutcomeRepository(nil)).(usecase.SupervisorTerminals); !ok {
		t.Fatal("the terminal repository must satisfy usecase.SupervisorTerminals")
	}
	control := usecase.NewAIRuntimeControlUsecase(repo, repo, nil, usecase.AIRuntimeControlOptions{})
	if _, ok := control.(usecase.SupervisorExecution); !ok {
		t.Fatal("the control usecase must satisfy usecase.SupervisorExecution")
	}
	if _, ok := control.(usecase.SupervisorFence); !ok {
		t.Fatal("the control usecase must satisfy usecase.SupervisorFence")
	}
	var _ usecase.SupervisorLease = (*usecase.LiveCreditLeaseLoop)(nil)
	var _ usecase.SupervisorLiveness = (*usecase.HTTPLiveCreditLivenessClient)(nil)
}

func TestFailureSupervisorIsOffByDefault(t *testing.T) {
	t.Setenv("LIVENTO_FAILURE_SUPERVISOR_ENABLED", "")
	if got := buildFailureSupervisor(context.Background(), nil, nil, nil, nil, nil, "", slog.Default()); got != nil {
		t.Fatal("with the flag unset nothing may be built")
	}
	t.Setenv("LIVENTO_FAILURE_SUPERVISOR_ENABLED", "false")
	if got := buildFailureSupervisor(context.Background(), nil, nil, nil, nil, nil, "", slog.Default()); got != nil {
		t.Fatal("with the flag false nothing may be built")
	}
}
