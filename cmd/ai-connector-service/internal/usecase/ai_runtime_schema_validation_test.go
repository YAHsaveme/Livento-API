package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestAIRuntimeTextAndBatchLimitsMatchProviderSchema(t *testing.T) {
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		Status:           domain.AIRuntimeSessionStatusActive,
		RuntimeSessionID: "runtime-1",
	}}
	control := NewAIRuntimeControlUsecase(
		repo,
		repo,
		NewDummyAIRuntime(nil),
		AIRuntimeControlOptions{},
	)

	if _, err := control.Say(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeSayRequest{
		Text: strings.Repeat("ạ", maxRuntimeSayLength),
	}); err != nil {
		t.Fatalf("Say() rejected a provider-valid Unicode payload: %v", err)
	}
	if _, err := control.Say(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeSayRequest{
		Text: strings.Repeat("ạ", maxRuntimeSayLength+1),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Say() error = %v, want validation error", err)
	}

	comments := make([]domain.AIRuntimeComment, maxRuntimeCommentBatch+1)
	for index := range comments {
		comments[index].Text = "valid"
	}
	if _, err := control.Ingest(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeIngestRequest{
		Comments: comments,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Ingest() error = %v, want validation error", err)
	}

	if _, err := control.Chat(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeChatRequest{
		Text:   "valid",
		Author: strings.Repeat("a", maxRuntimeChatAuthorLength+1),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Chat() error = %v, want validation error", err)
	}
}

func TestAIRuntimeProductAndPlanLimitsMatchProviderSchema(t *testing.T) {
	valid := domain.AIRuntimeProduct{
		ID:      "product-1",
		Name:    "Product",
		InStock: true,
	}
	tests := []struct {
		name    string
		product domain.AIRuntimeProduct
	}{
		{
			name: "id",
			product: domain.AIRuntimeProduct{
				ID:   strings.Repeat("i", maxRuntimeProductIDLength+1),
				Name: valid.Name,
			},
		},
		{
			name: "name",
			product: domain.AIRuntimeProduct{
				ID:   valid.ID,
				Name: strings.Repeat("n", maxRuntimeProductNameLength+1),
			},
		},
		{
			name: "description",
			product: domain.AIRuntimeProduct{
				ID:          valid.ID,
				Name:        valid.Name,
				Description: strings.Repeat("d", maxRuntimeDescriptionLength+1),
			},
		},
		{
			name: "colors",
			product: domain.AIRuntimeProduct{
				ID:     valid.ID,
				Name:   valid.Name,
				Colors: make([]string, maxRuntimeVariantOptions+1),
			},
		},
		{
			name: "features",
			product: domain.AIRuntimeProduct{
				ID:       valid.ID,
				Name:     valid.Name,
				Features: make([]string, maxRuntimeProductFeatures+1),
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateRuntimeProducts([]domain.AIRuntimeProduct{test.product}); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("validateRuntimeProducts() error = %v, want validation error", err)
			}
		})
	}

	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		Status:           domain.AIRuntimeSessionStatusActive,
		RuntimeSessionID: "runtime-1",
	}}
	control := NewAIRuntimeControlUsecase(
		repo,
		repo,
		NewDummyAIRuntime(nil),
		AIRuntimeControlOptions{},
	)
	if _, err := control.CreatePlan(context.Background(), "tenant-1", "stream-1", domain.AIRuntimePlanRequest{
		Products: []domain.AIRuntimeProduct{valid},
		Persona:  strings.Repeat("p", maxRuntimePersonaLength+1),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreatePlan() error = %v, want validation error", err)
	}
}

func TestAIRuntimeAvatarLimitsMatchProviderSchema(t *testing.T) {
	repo := &memoryRuntimeControlRepo{}
	avatars := NewAIRuntimeAvatarUsecase(
		repo,
		NewDummyAIRuntime(nil),
		AIRuntimeControlOptions{},
	)
	if _, err := avatars.CreateAvatar(context.Background(), "tenant-1", "actor-1", domain.CreateAIRuntimeAvatarRequest{
		AIHostID:    "host-1",
		RefPhotoURL: strings.Repeat("u", maxRuntimeReferenceURLLength+1),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateAvatar() URL error = %v, want validation error", err)
	}
	if _, err := avatars.CreateAvatar(context.Background(), "tenant-1", "actor-1", domain.CreateAIRuntimeAvatarRequest{
		AIHostID: "host-1",
		Voice:    strings.Repeat("v", maxRuntimeAvatarVoiceLength+1),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateAvatar() voice error = %v, want validation error", err)
	}
}
