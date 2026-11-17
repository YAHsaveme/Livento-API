package main

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

// Script-first authoring reaches its ports through interface assertions (a missing port fails closed at runtime,
// not at build time), so the production types must satisfy them.
func TestScriptFirstWiringTypesSatisfyThePorts(t *testing.T) {
	repo := repository.NewPostgresAIRuntimeControlRepository(nil)
	if _, ok := any(repo).(domain.StreamStatusReader); !ok {
		t.Fatal("the runtime-session repository must satisfy domain.StreamStatusReader, or authoring would refuse every stream")
	}
	if _, ok := any(repo).(domain.ScriptPreparationStore); !ok {
		t.Fatal("the runtime-session repository must satisfy domain.ScriptPreparationStore")
	}
	control := usecase.NewAIRuntimeControlUsecase(repo, repo, nil, usecase.AIRuntimeControlOptions{})
	if _, ok := control.(interface {
		PrepareChecks(context.Context, string, string) (*domain.PrepareCheckReport, error)
	}); !ok {
		t.Fatal("the control usecase must provide PrepareChecks")
	}
	manager := usecase.NewMerchantPreparationManager(nil, control, repo, nil, usecase.MerchantPreparationOptions{})
	if _, ok := manager.(usecase.MerchantScriptBinder); !ok {
		t.Fatal("the merchant preparation manager must satisfy usecase.MerchantScriptBinder, or main.go would wire no binder")
	}
	if _, ok := manager.(usecase.MerchantPrepareChecker); !ok {
		t.Fatal("the merchant preparation manager must satisfy usecase.MerchantPrepareChecker, or the prepare-check route answers 501")
	}
}
