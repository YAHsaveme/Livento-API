package main

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

type intakeRepoStub struct{}

func (intakeRepoStub) IntakeProduct(context.Context, string, string) (*domain.IntakeProduct, error) {
	return &domain.IntakeProduct{}, nil
}
func (intakeRepoStub) CommitIntakeClaims(context.Context, string, string, string, []domain.IntakeCommitFact) (*domain.IntakeCommitResult, error) {
	return &domain.IntakeCommitResult{}, nil
}

type intakeExtractorStub struct{}

func (intakeExtractorStub) ExtractProductIntake(context.Context, string, domain.IntakeProduct) (*usecase.ProductIntakeExtractResult, error) {
	return nil, nil
}

func envOf(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

func TestBuildProductIntakeRefusesWithoutTheRuntimeInternalToken(t *testing.T) {
	if _, err := buildProductIntake(intakeRepoStub{}, intakeExtractorStub{}, envOf(nil), nil); err == nil {
		t.Fatal("flag on without AI_RUNTIME_INTERNAL_TOKEN must refuse to start")
	}
}

func TestBuildProductIntakeRefusesARuntimeClientThatCannotExtract(t *testing.T) {
	if _, err := buildProductIntake(intakeRepoStub{}, struct{}{}, envOf(map[string]string{"AI_RUNTIME_INTERNAL_TOKEN": "x"}), nil); err == nil {
		t.Fatal("a Runtime client without ExtractProductIntake must be refused")
	}
}

func TestBuildProductIntakeBuildsWhenConfigured(t *testing.T) {
	svc, err := buildProductIntake(intakeRepoStub{}, intakeExtractorStub{}, envOf(map[string]string{"AI_RUNTIME_INTERNAL_TOKEN": "x"}), nil)
	if err != nil || svc == nil {
		t.Fatalf("svc=%v err=%v", svc, err)
	}
}
