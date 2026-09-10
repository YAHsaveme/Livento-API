package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type EventPublisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

type BillingConsumerOptions struct {
	Clock func() time.Time
}

type BillingConsumer struct {
	repo      domain.UsageRepository
	publisher EventPublisher
	logger    *slog.Logger
	clock     func() time.Time
}

func NewBillingConsumer(repo domain.UsageRepository, publisher EventPublisher, logger *slog.Logger, opts BillingConsumerOptions) *BillingConsumer {
	if logger == nil {
		logger = slog.Default()
	}
	clock := opts.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &BillingConsumer{
		repo:      repo,
		publisher: publisher,
		logger:    logger,
		clock:     clock,
	}
}

func (c *BillingConsumer) HandleUsageEvent(ctx context.Context, busEvent eventbus.Event) (*domain.RecordUsageResult, error) {
	now := c.clock().UTC()
	usageEvent, entries, skipped, err := NormalizeUsageEvent(busEvent, now)
	if skipped != nil {
		return skipped, err
	}
	if err != nil {
		return nil, err
	}
	if c.repo == nil {
		return nil, fmt.Errorf("usage repository is not configured")
	}

	result, err := c.repo.RecordUsage(ctx, usageEvent, entries)
	if err != nil {
		return nil, err
	}
	if result == nil {
		result = &domain.RecordUsageResult{
			Status:          domain.ResultStatusRecorded,
			TenantID:        usageEvent.TenantID,
			SourceEventID:   usageEvent.SourceEventID,
			EntriesReceived: len(entries),
			EntriesInserted: len(entries),
			InsertedEntries: entries,
			RecordedEntries: entries,
		}
	}
	if result.Status == "" {
		if result.EntriesInserted == 0 && !result.EventInserted {
			result.Status = domain.ResultStatusDuplicate
		} else {
			result.Status = domain.ResultStatusRecorded
		}
	}

	recordedEntries := result.RecordedEntries
	if len(recordedEntries) == 0 {
		recordedEntries = result.InsertedEntries
	}
	if err := c.publishRecordedUsage(ctx, usageEvent, recordedEntries); err != nil {
		return result, err
	}

	c.logger.Info("billing usage recorded",
		"tenant_id", result.TenantID,
		"source_event_id", result.SourceEventID,
		"status", result.Status,
		"entries_received", result.EntriesReceived,
		"entries_inserted", result.EntriesInserted,
	)
	return result, nil
}

func (c *BillingConsumer) publishRecordedUsage(ctx context.Context, usageEvent domain.UsageEvent, entries []domain.UsageLedgerEntry) error {
	if c.publisher == nil || len(entries) == 0 {
		return nil
	}

	for _, entry := range entries {
		payload := domain.UsageRecordedPayload{
			EventID:          entry.ID,
			TenantID:         entry.TenantID,
			UsageType:        entry.UsageType,
			Quantity:         entry.Quantity,
			Unit:             entry.Unit,
			BillableQuantity: entry.BillableQuantity,
			SourceEventID:    entry.SourceEventID,
			LedgerEntryID:    entry.ID,
			SessionID:        usageEvent.SessionID,
			AISessionID:      usageEvent.AISessionID,
			AIJobID:          usageEvent.AIJobID,
			OccurredAt:       entry.OccurredAt,
			Metadata:         cloneMap(entry.Metadata),
		}
		outEvent := eventbus.NewEvent(domain.TopicBillingUsageRecorded, domain.DefaultEventVersion, entry.TenantID, payload)
		outEvent.EventID = entry.ID
		outEvent.SessionID = usageEvent.SessionID
		outEvent.CorrelationID = usageEvent.CorrelationID

		if err := c.publisher.Publish(ctx, domain.TopicBillingUsageRecorded, outEvent); err != nil {
			return fmt.Errorf("publish billing usage recorded event: %w", err)
		}
	}
	return nil
}
