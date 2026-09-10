package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type fakeAIWebhookStore struct {
	claim           *domain.AIWebhookClaim
	claimErr        error
	claimedRecord   *domain.AIWebhookRecord
	lockUntil       time.Time
	storedResponses []*domain.AIResponseRecord
	appliedRequests []*domain.AIResponseRecord
	processedEvent  string
	failedEvent     string
	failedMessage   string
}

func (s *fakeAIWebhookStore) ClaimWebhookEvent(_ context.Context, record *domain.AIWebhookRecord, lockUntil time.Time) (*domain.AIWebhookClaim, error) {
	s.claimedRecord = record
	s.lockUntil = lockUntil
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	if s.claim != nil {
		return s.claim, nil
	}
	return &domain.AIWebhookClaim{Record: record, Acquired: true}, nil
}

func (s *fakeAIWebhookStore) StoreAIResponse(_ context.Context, record *domain.AIResponseRecord) error {
	s.storedResponses = append(s.storedResponses, record)
	return nil
}

func (s *fakeAIWebhookStore) ApplyAIResponseToRequest(_ context.Context, record *domain.AIResponseRecord) error {
	s.appliedRequests = append(s.appliedRequests, record)
	return nil
}

func (s *fakeAIWebhookStore) MarkWebhookEventProcessed(_ context.Context, _, eventID string, _ time.Time) error {
	s.processedEvent = eventID
	return nil
}

func (s *fakeAIWebhookStore) MarkWebhookEventFailed(_ context.Context, _, eventID, errorMessage string, _ time.Time) error {
	s.failedEvent = eventID
	s.failedMessage = errorMessage
	return nil
}

type fakeAIWebhookProcessor struct {
	calls int
	event domain.AIWebhookEvent
	err   error
}

func (p *fakeAIWebhookProcessor) SubmitJob(context.Context, string, string, domain.SubmitJobRequest) (*domain.GenerationJob, error) {
	return nil, nil
}

func (p *fakeAIWebhookProcessor) GetJob(context.Context, string, string) (*domain.GenerationJob, error) {
	return nil, nil
}

func (p *fakeAIWebhookProcessor) ListJobs(context.Context, domain.ListJobsFilter) ([]*domain.GenerationJob, error) {
	return nil, nil
}

func (p *fakeAIWebhookProcessor) HandleAIWebhookEvent(_ context.Context, event domain.AIWebhookEvent) error {
	p.calls++
	p.event = event
	return p.err
}

type fakeAIWebhookPublisher struct {
	topics []string
	events []eventbus.Event
	err    error
}

func (p *fakeAIWebhookPublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	p.topics = append(p.topics, topic)
	p.events = append(p.events, event)
	return p.err
}

func TestAIWebhookReceiverAcceptsSignedEventAndClaims(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	body := []byte(`{"event_id":"evt-1","event_type":"ai.response.completed","event_version":"1.0","tenant_id":"tenant-1","stream_id":"stream-1","ai_session_id":"ai-sess-1","request_id":"req-1","payload":{"text":"Xin chao"}}`)
	timestamp := "1781863200"
	secret := "secret"
	store := &fakeAIWebhookStore{}
	receiver := NewAIWebhookReceiver(nil, store, nil, nil, AIWebhookReceiverOptions{
		Secret:             secret,
		TimestampTolerance: 5 * time.Minute,
		LockTTL:            2 * time.Minute,
		Clock:              func() time.Time { return now },
	})

	result, err := receiver.Accept(context.Background(), domain.AIWebhookAcceptInput{
		Body:            body,
		SignatureHeader: signAIWebhook(secret, timestamp, body),
		TimestampHeader: timestamp,
		EventIDHeader:   "evt-1",
	})
	if err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
	if result.Status != "accepted" || !result.Acquired || result.EventID != "evt-1" {
		t.Fatalf("result = %#v, want accepted acquired evt-1", result)
	}
	if store.claimedRecord == nil {
		t.Fatal("webhook event was not claimed")
	}
	if !store.claimedRecord.SignatureValid || store.claimedRecord.PayloadHash == "" {
		t.Fatalf("claimed signature/hash = %v/%q", store.claimedRecord.SignatureValid, store.claimedRecord.PayloadHash)
	}
	if !store.lockUntil.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("lockUntil = %s, want %s", store.lockUntil, now.Add(2*time.Minute))
	}
}

func TestAIWebhookReceiverRejectsStaleTimestamp(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	body := []byte(`{"event_id":"evt-1","event_type":"ai.response.completed","tenant_id":"tenant-1","request_id":"req-1","payload":{}}`)
	timestamp := "1781862600"
	secret := "secret"
	receiver := NewAIWebhookReceiver(nil, &fakeAIWebhookStore{}, nil, nil, AIWebhookReceiverOptions{
		Secret:             secret,
		TimestampTolerance: 5 * time.Minute,
		Clock:              func() time.Time { return now },
	})

	_, err := receiver.Accept(context.Background(), domain.AIWebhookAcceptInput{
		Body:            body,
		SignatureHeader: signAIWebhook(secret, timestamp, body),
		TimestampHeader: timestamp,
	})
	if !errors.Is(err, domain.ErrAIWebhookUnauthorized) {
		t.Fatalf("Accept() error = %v, want ErrAIWebhookUnauthorized", err)
	}
}

func TestAIWebhookReceiverReturnsDuplicateWithoutAcquiring(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	body := []byte(`{"event_id":"evt-1","event_type":"ai.response.completed","tenant_id":"tenant-1","request_id":"req-1","payload":{}}`)
	store := &fakeAIWebhookStore{
		claim: &domain.AIWebhookClaim{
			Record: &domain.AIWebhookRecord{
				EventID: "evt-1",
				Status:  domain.AIWebhookStatusProcessed,
			},
			Duplicate: true,
		},
	}
	receiver := NewAIWebhookReceiver(nil, store, nil, nil, AIWebhookReceiverOptions{
		Clock: func() time.Time { return now },
	})

	result, err := receiver.Accept(context.Background(), domain.AIWebhookAcceptInput{Body: body})
	if err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
	if result.Status != "duplicate" || !result.Duplicate || result.Acquired {
		t.Fatalf("result = %#v, want duplicate without acquire", result)
	}
}

func TestAIWebhookReceiverProcessStoresAndPublishesAIResponse(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	store := &fakeAIWebhookStore{}
	processor := &fakeAIWebhookProcessor{}
	publisher := &fakeAIWebhookPublisher{}
	receiver := NewAIWebhookReceiver(processor, store, publisher, nil, AIWebhookReceiverOptions{
		Clock: func() time.Time { return now },
	})

	err := receiver.Process(context.Background(), domain.AIWebhookEvent{
		EventID:      "evt-response-1",
		EventType:    domain.AIEventResponseCompleted,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		StreamID:     "stream-1",
		AISessionID:  "ai-sess-1",
		RequestID:    "req-chat-1",
		Timestamp:    now,
		Payload: map[string]any{
			"text": "Gia 299k ban nhe",
		},
	})
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if len(store.storedResponses) != 1 || len(store.appliedRequests) != 1 {
		t.Fatalf("stored/applied = %d/%d, want 1/1", len(store.storedResponses), len(store.appliedRequests))
	}
	if processor.calls != 0 {
		t.Fatalf("processor calls = %d, want 0 for response event", processor.calls)
	}
	if len(publisher.topics) != 1 || publisher.topics[0] != domain.TopicAIResponseReceived {
		t.Fatalf("topics = %#v, want ai.response.received", publisher.topics)
	}
	if store.processedEvent != "evt-response-1" {
		t.Fatalf("processed event = %q, want evt-response-1", store.processedEvent)
	}
}

func TestAIWebhookReceiverProcessForwardsGenerationEvents(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	store := &fakeAIWebhookStore{}
	processor := &fakeAIWebhookProcessor{}
	publisher := &fakeAIWebhookPublisher{}
	receiver := NewAIWebhookReceiver(processor, store, publisher, nil, AIWebhookReceiverOptions{
		Clock: func() time.Time { return now },
	})

	err := receiver.Process(context.Background(), domain.AIWebhookEvent{
		EventID:   "evt-artifact-1",
		EventType: domain.AIEventArtifactReady,
		TenantID:  "tenant-1",
		RequestID: "req-1",
		AIJobID:   "ai-job-1",
		Payload: map[string]any{
			"artifact": map[string]any{
				"type": "audio",
				"url":  "https://cdn.example.com/tenant-1/jobs/ai-job-1/audio.wav",
			},
		},
	})
	if err != nil {
		t.Fatalf("Process() error = %v", err)
	}
	if processor.calls != 1 || processor.event.EventID != "evt-artifact-1" {
		t.Fatalf("processor = %d/%s, want 1/evt-artifact-1", processor.calls, processor.event.EventID)
	}
	if len(publisher.topics) != 1 || publisher.topics[0] != domain.AIEventArtifactReady {
		t.Fatalf("topics = %#v, want ai.artifact.ready", publisher.topics)
	}
}

func signAIWebhook(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
