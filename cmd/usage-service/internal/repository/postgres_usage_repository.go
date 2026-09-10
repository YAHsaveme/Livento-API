package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

type PostgresUsageRepository struct {
	db *pgxpool.Pool
}

func NewPostgresUsageRepository(db *pgxpool.Pool) *PostgresUsageRepository {
	return &PostgresUsageRepository{db: db}
}

func (r *PostgresUsageRepository) RecordUsage(ctx context.Context, event domain.UsageEvent, entries []domain.UsageLedgerEntry) (*domain.RecordUsageResult, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("postgres usage repository is not configured")
	}
	if strings.TrimSpace(event.TenantID) == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrUsageEventInvalid)
	}
	if strings.TrimSpace(event.SourceEventID) == "" {
		return nil, fmt.Errorf("%w: source_event_id is required", domain.ErrUsageEventInvalid)
	}

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin usage transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, event.TenantID); err != nil {
		return nil, fmt.Errorf("set usage tenant context: %w", err)
	}

	metadataJSON, err := marshalObject(event.Metadata)
	if err != nil {
		return nil, fmt.Errorf("marshal usage event metadata: %w", err)
	}

	var usageEventID string
	var existingPayloadHash string
	var eventInserted bool
	err = tx.QueryRow(ctx, `
WITH inserted AS (
    INSERT INTO billing_usage_events (
        id,
        tenant_id,
        source_event_id,
        event_type,
        event_version,
        request_id,
        correlation_id,
        session_id,
        ai_session_id,
        ai_job_id,
        source,
        source_payload_hash,
        status,
        metadata,
        occurred_at,
        recorded_at,
        created_at
    )
    VALUES (
        $1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''),
        $11, $12, $13, $14::jsonb, $15, $16, $17
    )
    ON CONFLICT (tenant_id, source_event_id) DO NOTHING
    RETURNING id::text, source_payload_hash, true AS inserted
)
SELECT id, source_payload_hash, inserted FROM inserted
UNION ALL
SELECT id::text, source_payload_hash, false AS inserted
FROM billing_usage_events
WHERE tenant_id = $2 AND source_event_id = $3
LIMIT 1
`,
		event.ID,
		event.TenantID,
		event.SourceEventID,
		event.EventType,
		event.EventVersion,
		event.RequestID,
		event.CorrelationID,
		event.SessionID,
		event.AISessionID,
		event.AIJobID,
		event.Source,
		event.SourcePayloadHash,
		event.Status,
		string(metadataJSON),
		event.OccurredAt,
		event.RecordedAt,
		event.CreatedAt,
	).Scan(&usageEventID, &existingPayloadHash, &eventInserted)
	if err != nil {
		return nil, fmt.Errorf("insert usage event: %w", err)
	}
	if !eventInserted && existingPayloadHash != "" && existingPayloadHash != event.SourcePayloadHash {
		return nil, fmt.Errorf("%w: source_event_id %q already exists with a different payload hash", domain.ErrUsageEventConflict, event.SourceEventID)
	}

	insertedEntries := make([]domain.UsageLedgerEntry, 0, len(entries))
	recordedEntries := make([]domain.UsageLedgerEntry, 0, len(entries))
	for _, entry := range entries {
		entry.TenantID = firstNonEmpty(entry.TenantID, event.TenantID)
		entry.UsageEventID = usageEventID
		entry.SourceEventID = firstNonEmpty(entry.SourceEventID, event.SourceEventID)
		if strings.TrimSpace(entry.IdempotencyKey) == "" {
			return nil, fmt.Errorf("%w: ledger idempotency key is required", domain.ErrUsageEventInvalid)
		}

		entryMetadataJSON, err := marshalObject(entry.Metadata)
		if err != nil {
			return nil, fmt.Errorf("marshal usage entry metadata: %w", err)
		}

		var insertedID string
		insertErr := tx.QueryRow(ctx, `
INSERT INTO billing_usage_ledger_entries (
    id,
    tenant_id,
    usage_event_id,
    source_event_id,
    usage_type,
    quantity,
    unit,
    billable_quantity,
    idempotency_key,
    metadata,
    occurred_at,
    created_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12)
ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
RETURNING id::text
`,
			entry.ID,
			entry.TenantID,
			entry.UsageEventID,
			entry.SourceEventID,
			entry.UsageType,
			entry.Quantity,
			entry.Unit,
			entry.BillableQuantity,
			entry.IdempotencyKey,
			string(entryMetadataJSON),
			entry.OccurredAt,
			entry.CreatedAt,
		).Scan(&insertedID)
		if insertErr != nil {
			if errors.Is(insertErr, pgx.ErrNoRows) {
				existingEntry, err := selectLedgerEntry(ctx, tx, entry.TenantID, entry.IdempotencyKey)
				if err != nil {
					return nil, fmt.Errorf("select existing usage ledger entry %s: %w", entry.UsageType, err)
				}
				recordedEntries = append(recordedEntries, existingEntry)
				continue
			}
			return nil, fmt.Errorf("insert usage ledger entry %s: %w", entry.UsageType, insertErr)
		}
		entry.ID = insertedID
		insertedEntries = append(insertedEntries, entry)
		recordedEntries = append(recordedEntries, entry)
	}

	if event.CostUSD > 0 {
		costInsert, err := tx.Exec(ctx, `
INSERT INTO budget_cost_events (
    tenant_id, usage_event_id, cost_idempotency_key, request_id, amount_usd, currency, source, occurred_at, created_at
)
VALUES ($1, $2, $3, NULLIF($4, ''), $5::numeric, 'USD', $6, $7, $8)
ON CONFLICT (tenant_id, cost_idempotency_key) DO NOTHING
`, event.TenantID, usageEventID, event.CostIdempotencyKey, event.RequestID, event.CostUSD.USDString(), event.Source, event.OccurredAt, event.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("insert budget cost event: %w", err)
		}
		if costInsert.RowsAffected() == 1 && event.RequestID != "" {
			if _, err := tx.Exec(ctx, `
UPDATE budget_reservations
SET status = 'committed', committed_at = $3
WHERE tenant_id = $1 AND request_id = $2 AND status = 'active'
`, event.TenantID, event.RequestID, event.RecordedAt); err != nil {
				return nil, fmt.Errorf("commit budget reservation: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit usage transaction: %w", err)
	}

	status := domain.ResultStatusRecorded
	if !eventInserted && len(insertedEntries) == 0 {
		status = domain.ResultStatusDuplicate
	}
	return &domain.RecordUsageResult{
		Status:          status,
		TenantID:        event.TenantID,
		UsageEventID:    usageEventID,
		SourceEventID:   event.SourceEventID,
		EventInserted:   eventInserted,
		EntriesReceived: len(entries),
		EntriesInserted: len(insertedEntries),
		InsertedEntries: insertedEntries,
		RecordedEntries: recordedEntries,
	}, nil
}

func selectLedgerEntry(ctx context.Context, tx pgx.Tx, tenantID string, idempotencyKey string) (domain.UsageLedgerEntry, error) {
	var entry domain.UsageLedgerEntry
	var metadataJSON []byte
	err := tx.QueryRow(ctx, `
SELECT
    id::text,
    tenant_id::text,
    usage_event_id::text,
    source_event_id,
    usage_type,
    quantity,
    unit,
    billable_quantity,
    idempotency_key,
    metadata,
    occurred_at,
    created_at
FROM billing_usage_ledger_entries
WHERE tenant_id = $1 AND idempotency_key = $2
`, tenantID, idempotencyKey).Scan(
		&entry.ID,
		&entry.TenantID,
		&entry.UsageEventID,
		&entry.SourceEventID,
		&entry.UsageType,
		&entry.Quantity,
		&entry.Unit,
		&entry.BillableQuantity,
		&entry.IdempotencyKey,
		&metadataJSON,
		&entry.OccurredAt,
		&entry.CreatedAt,
	)
	if err != nil {
		return domain.UsageLedgerEntry{}, err
	}
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &entry.Metadata); err != nil {
			return domain.UsageLedgerEntry{}, err
		}
	}
	return entry, nil
}

func marshalObject(value map[string]any) ([]byte, error) {
	if value == nil {
		value = map[string]any{}
	}
	return json.Marshal(value)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
