package usecase

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type dispatcherRepositoryStub struct {
	mu              sync.Mutex
	claims          []domain.CommentPublishClaim
	claimErr        error
	claimCalls      int
	batchSize       int
	maxAttempts     int
	retryBefore     time.Time
	leaseUntil      time.Time
	publishedClaims []domain.CommentPublishClaim
	failedClaims    []domain.CommentPublishClaim
	failureReasons  []string
	claimCalled     chan struct{}
	claimCalledOnce sync.Once
}

func (s *dispatcherRepositoryStub) ClaimPublishBatch(
	_ context.Context,
	batchSize,
	maxAttempts int,
	retryBefore,
	leaseUntil time.Time,
) ([]domain.CommentPublishClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claimCalls++
	s.batchSize = batchSize
	s.maxAttempts = maxAttempts
	s.retryBefore = retryBefore
	s.leaseUntil = leaseUntil
	if s.claimCalled != nil {
		s.claimCalledOnce.Do(func() { close(s.claimCalled) })
	}
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	claims := append([]domain.CommentPublishClaim(nil), s.claims...)
	s.claims = nil
	return claims, nil
}

func (s *dispatcherRepositoryStub) MarkPublished(
	_ context.Context,
	tenantID,
	inboxID,
	claimToken,
	_ string,
	_ time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishedClaims = append(s.publishedClaims, domain.CommentPublishClaim{
		TenantID:   tenantID,
		ClaimToken: claimToken,
		Record:     domain.CommentInboxRecord{ID: inboxID},
	})
	return nil
}

func (s *dispatcherRepositoryStub) MarkPublishFailed(
	_ context.Context,
	tenantID,
	inboxID,
	claimToken,
	reason string,
	_ time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failedClaims = append(s.failedClaims, domain.CommentPublishClaim{
		TenantID:   tenantID,
		ClaimToken: claimToken,
		Record:     domain.CommentInboxRecord{ID: inboxID},
	})
	s.failureReasons = append(s.failureReasons, reason)
	return nil
}

type dispatcherPublisherStub struct {
	mu     sync.Mutex
	events []eventbus.Event
	err    error
}

func (p *dispatcherPublisherStub) Publish(_ context.Context, topic string, event eventbus.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if topic != domain.TopicChatMessageReceived {
		return errors.New("unexpected topic")
	}
	if p.err != nil {
		return p.err
	}
	p.events = append(p.events, event)
	return nil
}

func validDispatcherClaim(tenantID, inboxID, rawEventID string, attempt int) domain.CommentPublishClaim {
	receivedAt := time.Date(2026, 8, 24, 9, 30, 0, 0, time.UTC)
	return domain.CommentPublishClaim{
		TenantID:   tenantID,
		ClaimToken: "claim-" + inboxID,
		Record: domain.CommentInboxRecord{
			ID:              inboxID,
			RawEventID:      rawEventID,
			PublishStatus:   domain.CommentPublishPublishing,
			PublishAttempts: attempt,
			CanonicalMessage: domain.NormalizedChatMessage{
				TenantID:       tenantID,
				SessionID:      "session-1",
				StreamID:       "session-1",
				CorrelationID:  "correlation-1",
				Message:        "Nội dung không được ghi log",
				NormalizedText: "Nội dung không được ghi log",
				ReceivedAt:     receivedAt,
			},
		},
	}
}

func dispatcherTestOptions() CommentDispatcherOptions {
	options := DefaultCommentDispatcherOptions()
	options.BatchSize = 2
	options.WorkerCount = 2
	options.MaxAttempts = 7
	return options
}

func TestCommentDispatcherSweepPublishesDeterministicTenantScopedClaims(t *testing.T) {
	now := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	repository := &dispatcherRepositoryStub{claims: []domain.CommentPublishClaim{
		validDispatcherClaim("tenant-1", "inbox-1", "raw-event-1", 2),
		validDispatcherClaim("tenant-2", "inbox-2", "raw-event-2", 4),
	}}
	publisher := &dispatcherPublisherStub{}
	dispatcher, err := NewCommentDispatcher(repository, publisher, nil, dispatcherTestOptions())
	if err != nil {
		t.Fatalf("NewCommentDispatcher() error = %v", err)
	}
	dispatcher.now = func() time.Time { return now }

	stats, err := dispatcher.sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep() error = %v", err)
	}
	if stats.Claimed != 2 || stats.Published != 2 || stats.Failed != 0 {
		t.Fatalf("stats = %#v, want 2 claimed and published", stats)
	}
	if repository.batchSize != 2 || repository.maxAttempts != 7 {
		t.Fatalf("claim bounds = %d/%d, want 2/7", repository.batchSize, repository.maxAttempts)
	}
	if !repository.retryBefore.Equal(now.Add(-dispatcher.options.RetryDelay)) || !repository.leaseUntil.Equal(now.Add(dispatcher.options.LeaseDuration)) {
		t.Fatalf("claim retry/lease window = %s/%s", repository.retryBefore, repository.leaseUntil)
	}
	if len(publisher.events) != 2 || len(repository.publishedClaims) != 2 {
		t.Fatalf("events/marks = %d/%d, want 2/2", len(publisher.events), len(repository.publishedClaims))
	}
	seen := make(map[string]string, len(publisher.events))
	for _, event := range publisher.events {
		seen[event.TenantID] = event.EventID
		if event.OccurredAt.IsZero() || event.EventType != domain.TopicChatMessageReceived {
			t.Fatalf("invalid event envelope: %#v", event)
		}
	}
	if seen["tenant-1"] != "raw-event-1" || seen["tenant-2"] != "raw-event-2" {
		t.Fatalf("deterministic event IDs by tenant = %#v", seen)
	}
}

func TestCommentDispatcherRejectsCrossTenantCanonicalPayload(t *testing.T) {
	claim := validDispatcherClaim("tenant-1", "inbox-1", "raw-event-1", 3)
	claim.Record.CanonicalMessage.TenantID = "tenant-2"
	repository := &dispatcherRepositoryStub{claims: []domain.CommentPublishClaim{claim}}
	publisher := &dispatcherPublisherStub{}
	dispatcher, err := NewCommentDispatcher(repository, publisher, nil, dispatcherTestOptions())
	if err != nil {
		t.Fatalf("NewCommentDispatcher() error = %v", err)
	}

	stats, err := dispatcher.sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep() error = %v", err)
	}
	if stats.Failed != 1 || len(publisher.events) != 0 || len(repository.failedClaims) != 1 {
		t.Fatalf("stats/events/failures = %#v/%d/%d", stats, len(publisher.events), len(repository.failedClaims))
	}
	if repository.failedClaims[0].TenantID != "tenant-1" {
		t.Fatalf("failure mutation tenant = %q, want row owner tenant-1", repository.failedClaims[0].TenantID)
	}
}

func TestCommentDispatcherLogsNoCommentOrPublisherErrorPayload(t *testing.T) {
	const sensitive = "CUSTOMER-COMMENT-SECRET"
	claim := validDispatcherClaim("tenant-1", "inbox-1", "raw-event-1", 7)
	claim.Record.CanonicalMessage.Message = sensitive
	claim.Record.CanonicalMessage.NormalizedText = sensitive
	repository := &dispatcherRepositoryStub{claims: []domain.CommentPublishClaim{claim}}
	publisher := &dispatcherPublisherStub{err: errors.New("publisher failure includes " + sensitive)}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	dispatcher, err := NewCommentDispatcher(repository, publisher, logger, dispatcherTestOptions())
	if err != nil {
		t.Fatalf("NewCommentDispatcher() error = %v", err)
	}

	stats, err := dispatcher.sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep() error = %v", err)
	}
	if stats.Failed != 1 || len(repository.failureReasons) != 1 {
		t.Fatalf("failed stats/reasons = %d/%d", stats.Failed, len(repository.failureReasons))
	}
	if strings.Contains(logs.String(), sensitive) || strings.Contains(repository.failureReasons[0], sensitive) {
		t.Fatalf("sensitive comment or publisher error leaked: logs=%s reason=%q", logs.String(), repository.failureReasons[0])
	}
}

func TestCommentDispatcherRunIsRaceSafeAndStopsGracefully(t *testing.T) {
	repository := &dispatcherRepositoryStub{claimCalled: make(chan struct{})}
	publisher := &dispatcherPublisherStub{}
	options := dispatcherTestOptions()
	options.PollInterval = 5 * time.Millisecond
	dispatcher, err := NewCommentDispatcher(repository, publisher, nil, options)
	if err != nil {
		t.Fatalf("NewCommentDispatcher() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- dispatcher.Run(ctx) }()
	select {
	case <-repository.claimCalled:
	case <-time.After(time.Second):
		t.Fatal("dispatcher did not perform its initial sweep")
	}

	deadline := time.Now().Add(time.Second)
	for !dispatcher.Ready() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !dispatcher.Ready() {
		t.Fatal("dispatcher did not become ready after a successful sweep")
	}

	var readers sync.WaitGroup
	for range 20 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 100 {
				_ = dispatcher.Ready()
				_ = dispatcher.Health()
			}
		}()
	}
	readers.Wait()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("dispatcher did not stop after cancellation")
	}
	if dispatcher.Ready() || dispatcher.Health().Running {
		t.Fatalf("dispatcher health after stop = %#v", dispatcher.Health())
	}
}

func TestCommentDispatcherRejectsUnsafeLeaseConfiguration(t *testing.T) {
	options := dispatcherTestOptions()
	options.LeaseDuration = options.PublishTimeout
	_, err := NewCommentDispatcher(&dispatcherRepositoryStub{}, &dispatcherPublisherStub{}, nil, options)
	if err == nil {
		t.Fatal("NewCommentDispatcher() error = nil, want unsafe lease rejection")
	}
}

func TestCommentDispatcherReadinessExpiresWhenSweepsStop(t *testing.T) {
	now := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	dispatcher, err := NewCommentDispatcher(
		&dispatcherRepositoryStub{},
		&dispatcherPublisherStub{},
		nil,
		dispatcherTestOptions(),
	)
	if err != nil {
		t.Fatalf("NewCommentDispatcher() error = %v", err)
	}
	dispatcher.now = func() time.Time { return now }
	if !dispatcher.state.start() {
		t.Fatal("dispatcher state did not start")
	}
	dispatcher.state.recordSweep(now, commentDispatchStats{}, true)
	if !dispatcher.Ready() {
		t.Fatal("dispatcher should be ready after a successful current sweep")
	}
	dispatcher.now = func() time.Time {
		return now.Add(dispatcher.options.LeaseDuration + dispatcher.options.PollInterval + time.Nanosecond)
	}
	if dispatcher.Ready() {
		t.Fatal("dispatcher should be unready after its sweep freshness window")
	}
}
