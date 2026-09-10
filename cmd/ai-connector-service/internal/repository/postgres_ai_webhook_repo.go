package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const aiWebhookColumns = `
	id,
	source,
	event_id,
	event_type,
	event_version,
	tenant_id,
	stream_id,
	ai_session_id,
	ai_job_id,
	request_id,
	signature_valid,
	signature_header,
	timestamp_header,
	payload_hash,
	raw_payload,
	status,
	attempt_count,
	locked_until,
	received_at,
	processed_at,
	failed_at,
	error_message,
	created_at,
	updated_at`

type postgresAIWebhookRepo struct {
	db *pgxpool.Pool
}

func NewPostgresAIWebhookRepository(db *pgxpool.Pool) domain.AIWebhookRepository {
	return &postgresAIWebhookRepo{db: db}
}

func (r *postgresAIWebhookRepo) ClaimWebhookEvent(ctx context.Context, record *domain.AIWebhookRecord, lockUntil time.Time) (*domain.AIWebhookClaim, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin ai webhook claim tx: %w", err)
	}
	defer tx.Rollback(ctx)

	inserted, err := insertAIWebhookEvent(ctx, tx, record, lockUntil)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai webhook claim tx: %w", err)
		}
		return &domain.AIWebhookClaim{Record: inserted, Acquired: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	existing, err := selectAIWebhookForUpdate(ctx, tx, record.Source, record.EventID)
	if err != nil {
		return nil, err
	}

	if existing.PayloadHash != record.PayloadHash {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai webhook conflict tx: %w", err)
		}
		return &domain.AIWebhookClaim{
			Record:    existing,
			Duplicate: true,
			Conflict:  true,
		}, nil
	}

	now := time.Now().UTC()
	if existing.Status == domain.AIWebhookStatusProcessed {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai webhook duplicate tx: %w", err)
		}
		return &domain.AIWebhookClaim{
			Record:    existing,
			Duplicate: true,
		}, nil
	}

	if existing.Status == domain.AIWebhookStatusProcessing &&
		existing.LockedUntil != nil &&
		existing.LockedUntil.After(now) {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai webhook locked duplicate tx: %w", err)
		}
		return &domain.AIWebhookClaim{
			Record:    existing,
			Duplicate: true,
		}, nil
	}

	claimed, err := reclaimAIWebhookEvent(ctx, tx, record, lockUntil)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit ai webhook reclaim tx: %w", err)
	}
	return &domain.AIWebhookClaim{Record: claimed, Acquired: true}, nil
}

func (r *postgresAIWebhookRepo) StoreAIResponse(ctx context.Context, record *domain.AIResponseRecord) error {
	payload := record.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	payloadJSON, err := marshalJSON(payload)
	if err != nil {
		return fmt.Errorf("marshal ai response payload: %w", err)
	}

	query := `
		WITH matched_request AS (
			SELECT id
			FROM ai_requests
			WHERE tenant_id = $1 AND request_id = $2
			ORDER BY created_at DESC
			LIMIT 1
		),
		matched_webhook AS (
			SELECT id
			FROM webhook_events
			WHERE source = $3 AND event_id = $4
			LIMIT 1
		)
		INSERT INTO ai_responses (
			tenant_id, ai_request_id, webhook_event_id, request_id, ai_job_id,
			ai_session_id, stream_id, event_id, event_type, payload, received_at
		) VALUES (
			$1,
			(SELECT id FROM matched_request),
			(SELECT id FROM matched_webhook),
			$2,$5,$6,$7,$4,$8,$9,$10
		)
		ON CONFLICT (event_id) DO NOTHING`

	_, err = r.db.Exec(ctx, query,
		record.TenantID,
		nullableString(record.RequestID),
		domain.AIWebhookSourceRuntime,
		record.EventID,
		nullableString(record.AIJobID),
		nullableString(record.AISessionID),
		nullableString(record.StreamID),
		record.EventType,
		payloadJSON,
		record.ReceivedAt,
	)
	if err != nil {
		return fmt.Errorf("store ai response: %w", err)
	}
	return nil
}

func (r *postgresAIWebhookRepo) ApplyAIResponseToRequest(ctx context.Context, record *domain.AIResponseRecord) error {
	if strings.TrimSpace(record.RequestID) == "" {
		return nil
	}

	status := domain.AIRequestStatusCompleted
	errorMessage := ""
	if record.EventType == domain.AIEventResponseFailed {
		status = domain.AIRequestStatusFailed
		errorMessage = extractAIResponseError(record.Payload)
	}

	payloadJSON, err := marshalJSON(record.Payload)
	if err != nil {
		return fmt.Errorf("marshal ai response request patch: %w", err)
	}

	query := `
		UPDATE ai_requests
		SET status = $1,
			ai_job_id = COALESCE(NULLIF($2, ''), ai_job_id),
			response_payload = $3,
			error_message = NULLIF($4, ''),
			locked_until = NULL,
			completed_at = CASE WHEN $1 = 'completed' THEN $5 ELSE completed_at END,
			updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $6 AND request_id = $7`

	_, err = r.db.Exec(ctx, query,
		string(status),
		record.AIJobID,
		payloadJSON,
		errorMessage,
		record.ReceivedAt,
		record.TenantID,
		record.RequestID,
	)
	if err != nil {
		return fmt.Errorf("apply ai response to request: %w", err)
	}
	return nil
}

func (r *postgresAIWebhookRepo) MarkWebhookEventProcessed(ctx context.Context, source, eventID string, processedAt time.Time) error {
	query := `
		UPDATE webhook_events
		SET status = $1,
			processed_at = $2,
			failed_at = NULL,
			error_message = NULL,
			locked_until = NULL,
			updated_at = CURRENT_TIMESTAMP
		WHERE source = $3 AND event_id = $4`
	tag, err := r.db.Exec(ctx, query, domain.AIWebhookStatusProcessed, processedAt, source, eventID)
	if err != nil {
		return fmt.Errorf("mark ai webhook processed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrAIWebhookNotFound
	}
	return nil
}

func (r *postgresAIWebhookRepo) MarkWebhookEventFailed(ctx context.Context, source, eventID, errorMessage string, failedAt time.Time) error {
	query := `
		UPDATE webhook_events
		SET status = $1,
			failed_at = $2,
			error_message = $3,
			locked_until = NULL,
			updated_at = CURRENT_TIMESTAMP
		WHERE source = $4 AND event_id = $5`
	tag, err := r.db.Exec(ctx, query, domain.AIWebhookStatusFailed, failedAt, errorMessage, source, eventID)
	if err != nil {
		return fmt.Errorf("mark ai webhook failed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrAIWebhookNotFound
	}
	return nil
}

func insertAIWebhookEvent(ctx context.Context, tx pgx.Tx, record *domain.AIWebhookRecord, lockUntil time.Time) (*domain.AIWebhookRecord, error) {
	rawPayloadJSON, err := marshalJSON(record.RawPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal raw ai webhook payload: %w", err)
	}

	query := `INSERT INTO webhook_events (
			source, event_id, event_type, event_version, tenant_id,
			stream_id, ai_session_id, ai_job_id, request_id,
			signature_valid, signature_header, timestamp_header,
			payload_hash, raw_payload, status, attempt_count,
			locked_until, received_at
		) VALUES (
			$1,$2,$3,$4,$5,
			$6,$7,$8,$9,
			$10,$11,$12,
			$13,$14,$15,$16,
			$17,$18
		)
		ON CONFLICT (source, event_id) DO NOTHING
		RETURNING ` + aiWebhookColumns

	row := tx.QueryRow(ctx, query,
		record.Source,
		record.EventID,
		record.EventType,
		nullableString(record.EventVersion),
		record.TenantID,
		nullableString(record.StreamID),
		nullableString(record.AISessionID),
		nullableString(record.AIJobID),
		nullableString(record.RequestID),
		record.SignatureValid,
		nullableString(record.SignatureHeader),
		nullableString(record.TimestampHeader),
		record.PayloadHash,
		rawPayloadJSON,
		domain.AIWebhookStatusProcessing,
		1,
		lockUntil,
		record.ReceivedAt,
	)
	return scanAIWebhookRecord(row)
}

func selectAIWebhookForUpdate(ctx context.Context, tx pgx.Tx, source, eventID string) (*domain.AIWebhookRecord, error) {
	query := `SELECT ` + aiWebhookColumns + `
		FROM webhook_events
		WHERE source = $1 AND event_id = $2
		FOR UPDATE`
	row := tx.QueryRow(ctx, query, source, eventID)
	record, err := scanAIWebhookRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrAIWebhookNotFound
		}
		return nil, fmt.Errorf("select ai webhook for update: %w", err)
	}
	return record, nil
}

func reclaimAIWebhookEvent(ctx context.Context, tx pgx.Tx, record *domain.AIWebhookRecord, lockUntil time.Time) (*domain.AIWebhookRecord, error) {
	rawPayloadJSON, err := marshalJSON(record.RawPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal raw ai webhook payload: %w", err)
	}

	query := `UPDATE webhook_events
		SET event_type = $1,
			event_version = $2,
			tenant_id = $3,
			stream_id = $4,
			ai_session_id = $5,
			ai_job_id = $6,
			request_id = $7,
			signature_valid = $8,
			signature_header = $9,
			timestamp_header = $10,
			raw_payload = $11,
			status = $12,
			attempt_count = attempt_count + 1,
			locked_until = $13,
			failed_at = NULL,
			error_message = NULL,
			updated_at = CURRENT_TIMESTAMP
		WHERE source = $14 AND event_id = $15
		RETURNING ` + aiWebhookColumns

	row := tx.QueryRow(ctx, query,
		record.EventType,
		nullableString(record.EventVersion),
		record.TenantID,
		nullableString(record.StreamID),
		nullableString(record.AISessionID),
		nullableString(record.AIJobID),
		nullableString(record.RequestID),
		record.SignatureValid,
		nullableString(record.SignatureHeader),
		nullableString(record.TimestampHeader),
		rawPayloadJSON,
		domain.AIWebhookStatusProcessing,
		lockUntil,
		record.Source,
		record.EventID,
	)
	return scanAIWebhookRecord(row)
}

func scanAIWebhookRecord(row scanner) (*domain.AIWebhookRecord, error) {
	record := &domain.AIWebhookRecord{}
	var (
		eventVersion, streamID, aiSessionID, aiJobID, requestID *string
		signatureHeader, timestampHeader, errorMessage          *string
		rawPayloadJSON                                          []byte
	)

	err := row.Scan(
		&record.ID,
		&record.Source,
		&record.EventID,
		&record.EventType,
		&eventVersion,
		&record.TenantID,
		&streamID,
		&aiSessionID,
		&aiJobID,
		&requestID,
		&record.SignatureValid,
		&signatureHeader,
		&timestampHeader,
		&record.PayloadHash,
		&rawPayloadJSON,
		&record.Status,
		&record.AttemptCount,
		&record.LockedUntil,
		&record.ReceivedAt,
		&record.ProcessedAt,
		&record.FailedAt,
		&errorMessage,
		&record.CreatedAt,
		&record.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	setNullableString(&record.EventVersion, eventVersion)
	setNullableString(&record.StreamID, streamID)
	setNullableString(&record.AISessionID, aiSessionID)
	setNullableString(&record.AIJobID, aiJobID)
	setNullableString(&record.RequestID, requestID)
	setNullableString(&record.SignatureHeader, signatureHeader)
	setNullableString(&record.TimestampHeader, timestampHeader)
	setNullableString(&record.ErrorMessage, errorMessage)
	if rawPayloadJSON != nil {
		if err := unmarshalJSON(rawPayloadJSON, &record.RawPayload); err != nil {
			return nil, fmt.Errorf("unmarshal raw ai webhook payload: %w", err)
		}
	}
	return record, nil
}

func extractAIResponseError(payload map[string]any) string {
	if len(payload) == 0 {
		return ""
	}
	for _, key := range []string{"error_message", "message", "reason"} {
		if value, ok := payload[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if errorValue, ok := payload["error"].(map[string]any); ok {
		for _, key := range []string{"message", "error_message", "reason"} {
			if value, ok := errorValue[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}
