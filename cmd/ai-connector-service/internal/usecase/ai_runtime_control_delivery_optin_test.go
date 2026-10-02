package usecase

import (
	"context"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// recordingEventsProvider embeds the dummy provider to satisfy the full
// interface and records the request the control usecase forwards upstream.
type recordingEventsProvider struct {
	*DummyAIRuntime
	requests []domain.AIRuntimeEventsRequest
}

func (p *recordingEventsProvider) Events(_ context.Context, _ string, req domain.AIRuntimeEventsRequest) (domain.AIRuntimeEventsResponse, error) {
	p.requests = append(p.requests, req)
	return p.DummyAIRuntime.Events(context.Background(), "", req)
}

// P0-FB-013 F1: the opt-in is deliberately scoped to the Facebook live-chat
// path. The Studio Chat/Ingest paths keep the legacy contract, because their
// responses are the accepted/duplicate/rejected counters the Studio UI is
// built on and no durable retry consumes their per-event truth.
func TestStudioEventPathsDoNotOptIntoDeliveryOutcomes(t *testing.T) {
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		Status:           domain.AIRuntimeSessionStatusActive,
		RuntimeSessionID: "runtime-1",
	}}
	provider := &recordingEventsProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})

	if _, err := control.Chat(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeChatRequest{
		Text: "hello from studio",
	}); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if _, err := control.Ingest(context.Background(), "tenant-1", "stream-1", domain.AIRuntimeIngestRequest{
		Comments: []domain.AIRuntimeComment{{Text: "hello from ingest"}},
	}); err != nil {
		t.Fatalf("Ingest() error = %v", err)
	}

	if len(provider.requests) != 2 {
		t.Fatalf("upstream events calls = %d, want 2 (Chat, Ingest)", len(provider.requests))
	}
	for i, req := range provider.requests {
		if req.DeliveryOutcomesV1 {
			t.Errorf("upstream events request %d opted into delivery_outcomes_v1, want the legacy contract", i)
		}
	}
}
