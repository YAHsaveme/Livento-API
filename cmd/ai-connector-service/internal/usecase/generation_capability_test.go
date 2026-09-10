package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestGenerationSubmissionFailsBeforePersistWhenCapabilityDisabled(t *testing.T) {
	uc := NewGenerationJobUsecaseWithOptions(nil, nil, nil, nil, GenerationJobOptions{
		SubmissionDisabled: true,
	})

	job, err := uc.SubmitJob(context.Background(), "tenant-1", "user-1", domain.SubmitJobRequest{})
	if job != nil {
		t.Fatalf("job = %#v, want nil", job)
	}
	if !errors.Is(err, domain.ErrGenerationUnavailable) {
		t.Fatalf("error = %v, want ErrGenerationUnavailable", err)
	}
}
