package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

const (
	maxCommentDispatcherBatchSize = 500
	commentStateUpdateTimeout     = 2 * time.Second
)

var ErrCommentDispatcherAlreadyRunning = errors.New("comment dispatcher is already running")

type CommentDispatcherOptions struct {
	BatchSize      int
	WorkerCount    int
	MaxAttempts    int
	PollInterval   time.Duration
	RetryDelay     time.Duration
	LeaseDuration  time.Duration
	PublishTimeout time.Duration
}

func DefaultCommentDispatcherOptions() CommentDispatcherOptions {
	return CommentDispatcherOptions{
		BatchSize:      16,
		WorkerCount:    4,
		MaxAttempts:    10,
		PollInterval:   2 * time.Second,
		RetryDelay:     5 * time.Second,
		LeaseDuration:  time.Minute,
		PublishTimeout: 10 * time.Second,
	}
}

func (o CommentDispatcherOptions) Validate() error {
	if o.BatchSize <= 0 || o.BatchSize > maxCommentDispatcherBatchSize {
		return fmt.Errorf("comment dispatcher batch size must be between 1 and %d", maxCommentDispatcherBatchSize)
	}
	if o.WorkerCount <= 0 || o.WorkerCount > o.BatchSize {
		return errors.New("comment dispatcher worker count must be between 1 and batch size")
	}
	if o.MaxAttempts <= 0 {
		return errors.New("comment dispatcher max attempts must be positive")
	}
	if o.PollInterval <= 0 || o.RetryDelay <= 0 || o.LeaseDuration <= 0 || o.PublishTimeout <= 0 {
		return errors.New("comment dispatcher durations must be positive")
	}
	rounds := (o.BatchSize + o.WorkerCount - 1) / o.WorkerCount
	minimumLease := time.Duration(rounds)*(o.PublishTimeout+commentStateUpdateTimeout) + o.PollInterval
	if o.LeaseDuration < minimumLease {
		return fmt.Errorf("comment dispatcher lease duration must be at least %s for the configured batch and workers", minimumLease)
	}
	return nil
}

type CommentDispatcherHealth struct {
	Running       bool
	Initialized   bool
	Ready         bool
	LastSweepOK   bool
	LastSweepAt   time.Time
	LastClaimed   int
	LastPublished int
	LastFailed    int
}

type commentDispatcherState struct {
	mu     sync.RWMutex
	health CommentDispatcherHealth
}

func (s *commentDispatcherState) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.health.Running {
		return false
	}
	s.health = CommentDispatcherHealth{Running: true}
	return true
}

func (s *commentDispatcherState) stop() {
	s.mu.Lock()
	s.health.Running = false
	s.health.Ready = false
	s.mu.Unlock()
}

func (s *commentDispatcherState) recordSweep(at time.Time, stats commentDispatchStats, ok bool) {
	s.mu.Lock()
	s.health.Initialized = s.health.Initialized || ok
	s.health.LastSweepOK = ok
	s.health.LastSweepAt = at.UTC()
	s.health.LastClaimed = stats.Claimed
	s.health.LastPublished = stats.Published
	s.health.LastFailed = stats.Failed
	s.health.Ready = s.health.Running && s.health.Initialized && ok
	s.mu.Unlock()
}

func (s *commentDispatcherState) snapshot() CommentDispatcherHealth {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.health
}

type CommentDispatcher struct {
	repository domain.CommentInboxDispatchRepository
	publisher  Publisher
	logger     *slog.Logger
	options    CommentDispatcherOptions
	state      commentDispatcherState
	now        func() time.Time
}

func NewCommentDispatcher(
	repository domain.CommentInboxDispatchRepository,
	publisher Publisher,
	logger *slog.Logger,
	options CommentDispatcherOptions,
) (*CommentDispatcher, error) {
	if repository == nil {
		return nil, errors.New("comment dispatcher repository is required")
	}
	if publisher == nil {
		return nil, errors.New("comment dispatcher publisher is required")
	}
	if err := options.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &CommentDispatcher{
		repository: repository,
		publisher:  publisher,
		logger:     logger,
		options:    options,
		now:        func() time.Time { return time.Now().UTC() },
	}, nil
}

func (d *CommentDispatcher) Ready() bool {
	return d.Health().Ready
}

func (d *CommentDispatcher) Health() CommentDispatcherHealth {
	health := d.state.snapshot()
	if !health.Ready {
		return health
	}
	age := d.now().Sub(health.LastSweepAt)
	if age < 0 || age > d.options.LeaseDuration+d.options.PollInterval {
		health.Ready = false
	}
	return health
}

func (d *CommentDispatcher) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("comment dispatcher context is required")
	}
	if !d.state.start() {
		return ErrCommentDispatcherAlreadyRunning
	}
	defer d.state.stop()

	d.logger.Info("comment inbox dispatcher started",
		"batch_size", d.options.BatchSize,
		"worker_count", d.options.WorkerCount,
		"max_attempts", d.options.MaxAttempts,
	)
	defer d.logger.Info("comment inbox dispatcher stopped")

	for {
		if ctx.Err() != nil {
			return nil
		}

		stats, err := d.sweep(ctx)
		if err != nil && ctx.Err() != nil {
			return nil
		}
		d.state.recordSweep(d.now(), stats, err == nil)
		if err != nil {
			d.logger.Error("comment inbox dispatcher sweep failed", "error_kind", "claim_batch")
		} else if stats.Claimed > 0 {
			d.logger.Info("comment inbox dispatcher sweep completed",
				"claimed", stats.Claimed,
				"published", stats.Published,
				"failed", stats.Failed,
			)
		}

		timer := time.NewTimer(d.options.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

type commentDispatchStats struct {
	Claimed   int
	Published int
	Failed    int
}

type commentDispatchOutcome struct {
	TenantID    string
	InboxID     string
	Attempt     int
	Published   bool
	Skipped     bool
	Exhausted   bool
	FailureKind string
}

func (d *CommentDispatcher) sweep(ctx context.Context) (commentDispatchStats, error) {
	now := d.now()
	claims, err := d.repository.ClaimPublishBatch(
		ctx,
		d.options.BatchSize,
		d.options.MaxAttempts,
		now.Add(-d.options.RetryDelay),
		now.Add(d.options.LeaseDuration),
	)
	if err != nil {
		return commentDispatchStats{}, err
	}

	stats := commentDispatchStats{Claimed: len(claims)}
	if len(claims) == 0 {
		return stats, nil
	}

	jobs := make(chan domain.CommentPublishClaim, len(claims))
	outcomes := make(chan commentDispatchOutcome, len(claims))
	workerCount := min(d.options.WorkerCount, len(claims))
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for claim := range jobs {
				if ctx.Err() != nil {
					outcomes <- commentDispatchOutcome{Skipped: true}
					continue
				}
				outcomes <- d.dispatchClaim(ctx, claim)
			}
		}()
	}
	for _, claim := range claims {
		jobs <- claim
	}
	close(jobs)
	workers.Wait()
	close(outcomes)

	for outcome := range outcomes {
		if outcome.Skipped {
			continue
		}
		if outcome.Published {
			stats.Published++
			continue
		}
		stats.Failed++
		d.logger.Warn("comment inbox dispatch failed",
			"tenant_id", outcome.TenantID,
			"inbox_id", outcome.InboxID,
			"attempt", outcome.Attempt,
			"attempts_exhausted", outcome.Exhausted,
			"error_kind", outcome.FailureKind,
		)
	}
	return stats, nil
}

func (d *CommentDispatcher) dispatchClaim(ctx context.Context, claim domain.CommentPublishClaim) commentDispatchOutcome {
	outcome := commentDispatchOutcome{
		TenantID:  claim.TenantID,
		InboxID:   claim.Record.ID,
		Attempt:   claim.Record.PublishAttempts,
		Exhausted: claim.Record.PublishAttempts >= d.options.MaxAttempts,
	}
	if err := validateCommentPublishClaim(claim); err != nil {
		outcome.FailureKind = "invalid_canonical_record"
		if d.markClaimFailed(ctx, claim, "invalid canonical comment record") != nil {
			outcome.FailureKind = "failure_state_update"
		}
		return outcome
	}

	event := canonicalCommentEvent(claim.TenantID, &claim.Record)
	publishCtx, cancelPublish := context.WithTimeout(ctx, d.options.PublishTimeout)
	err := d.publisher.Publish(publishCtx, domain.TopicChatMessageReceived, event)
	cancelPublish()
	if err != nil {
		outcome.FailureKind = commentDispatchErrorKind(err)
		if d.markClaimFailed(ctx, claim, "raw moderation event publish failed") != nil {
			outcome.FailureKind = "failure_state_update"
		}
		return outcome
	}

	stateCtx, cancelState := context.WithTimeout(context.WithoutCancel(ctx), commentStateUpdateTimeout)
	err = d.repository.MarkPublished(
		stateCtx,
		claim.TenantID,
		claim.Record.ID,
		claim.ClaimToken,
		claim.Record.RawEventID,
		d.now(),
	)
	cancelState()
	if err != nil {
		outcome.FailureKind = "success_state_update"
		return outcome
	}

	outcome.Published = true
	return outcome
}

func (d *CommentDispatcher) markClaimFailed(ctx context.Context, claim domain.CommentPublishClaim, reason string) error {
	stateCtx, cancelState := context.WithTimeout(context.WithoutCancel(ctx), commentStateUpdateTimeout)
	defer cancelState()
	return d.repository.MarkPublishFailed(
		stateCtx,
		claim.TenantID,
		claim.Record.ID,
		claim.ClaimToken,
		reason,
		d.now(),
	)
}

func validateCommentPublishClaim(claim domain.CommentPublishClaim) error {
	message := claim.Record.CanonicalMessage
	if claim.TenantID == "" || claim.ClaimToken == "" || claim.Record.ID == "" || claim.Record.RawEventID == "" {
		return errors.New("comment publish claim identity is incomplete")
	}
	if message.TenantID != claim.TenantID || message.SessionID == "" || message.ReceivedAt.IsZero() {
		return errors.New("canonical comment tenant or session binding is invalid")
	}
	return nil
}

func canonicalCommentEvent(tenantID string, record *domain.CommentInboxRecord) eventbus.Event {
	return eventbus.Event{
		EventID:       record.RawEventID,
		EventType:     domain.TopicChatMessageReceived,
		EventVersion:  domain.EventVersion,
		TenantID:      tenantID,
		SessionID:     record.CanonicalMessage.SessionID,
		CorrelationID: record.CanonicalMessage.CorrelationID,
		OccurredAt:    record.CanonicalMessage.ReceivedAt,
		Payload:       record.CanonicalMessage,
	}
}

func commentDispatchErrorKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "publish_timeout"
	case errors.Is(err, context.Canceled):
		return "publish_canceled"
	default:
		return "publish_error"
	}
}
