package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const aiRequestColumns = `
	id,
	tenant_id,
	stream_id,
	request_id,
	idempotency_key,
	ai_session_id,
	ai_job_id,
	source_event_id,
	event_type,
	status,
	payload_hash,
	request_payload,
	response_payload,
	error_message,
	attempt_count,
	locked_until,
	completed_at,
	created_at,
	updated_at`

type postgresAIRequestRepo struct {
	db *pgxpool.Pool
}

func NewPostgresAIRequestRepository(db *pgxpool.Pool) domain.AIRequestRepository {
	return &postgresAIRequestRepo{db: db}
}

func (r *postgresAIRequestRepo) ClaimAIRequest(ctx context.Context, record *domain.AIRequestRecord, lockUntil time.Time) (*domain.AIRequestClaim, error) {
	if record == nil {
		return nil, fmt.Errorf("ai request record is required")
	}

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin ai request claim transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = now
	}
	if record.Status == "" {
		record.Status = domain.AIRequestStatusProcessing
	}
	if record.AttemptCount <= 0 {
		record.AttemptCount = 1
	}

	inserted, err := insertAIRequest(ctx, tx, record, lockUntil)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai request claim: %w", err)
		}
		return &domain.AIRequestClaim{Record: inserted, Acquired: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	existing, err := selectAIRequestForUpdate(ctx, tx, record.TenantID, record.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if existing.PayloadHash != record.PayloadHash {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai request conflict: %w", err)
		}
		return &domain.AIRequestClaim{
			Record:    existing,
			Duplicate: true,
			Conflict:  true,
		}, nil
	}

	// A bounded retry exhaustion is terminal in the same way a completed or
	// skipped identity is. Reclaiming it here would hand a redelivery a fresh
	// retry budget and defeat the bound.
	if existing.Status == domain.AIRequestStatusCompleted ||
		existing.Status == domain.AIRequestStatusSkipped ||
		existing.Status == domain.AIRequestStatusNonDeliverable {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai request duplicate: %w", err)
		}
		return &domain.AIRequestClaim{
			Record:    existing,
			Duplicate: true,
		}, nil
	}

	if existing.Status == domain.AIRequestStatusProcessing &&
		existing.LockedUntil != nil &&
		existing.LockedUntil.After(now) {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit ai request in-progress duplicate: %w", err)
		}
		return &domain.AIRequestClaim{
			Record:    existing,
			Duplicate: true,
		}, nil
	}

	claimed, err := reclaimAIRequest(ctx, tx, record, lockUntil)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit ai request reclaim: %w", err)
	}
	return &domain.AIRequestClaim{
		Record:    claimed,
		Acquired:  true,
		Duplicate: true,
	}, nil
}

func (r *postgresAIRequestRepo) CompleteAIRequest(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, patch domain.AIRequestCompletion) (*domain.AIRequestRecord, error) {
	responseJSON, err := marshalJSON(patch.ResponsePayload)
	if err != nil {
		return nil, fmt.Errorf("marshal ai request response payload: %w", err)
	}
	completedAt := patch.CompletedAt
	if completedAt.IsZero() {
		completedAt = time.Now().UTC()
	}

	// Two independent fences, both required. A terminal status is final, so a
	// worker must not resurrect a record a newer claim or outcome resolved. And
	// only the claim holder may write: attempt_count is the lease token that
	// ClaimAIRequest returned and every reclaim increments, so a worker whose
	// lock expired and was taken over no longer matches. Without the second
	// fence a stale worker could resolve a newer claim that is still in flight.
	query := `UPDATE ai_requests
		SET status = $1,
			ai_job_id = $2,
			response_payload = $3,
			error_message = NULL,
			locked_until = NULL,
			completed_at = $4
		WHERE tenant_id = $5 AND idempotency_key = $6
			AND attempt_count = $7
			AND status NOT IN ('completed', 'skipped', 'non_deliverable')
		RETURNING ` + aiRequestColumns

	row := r.db.QueryRow(ctx, query,
		string(domain.AIRequestStatusCompleted),
		nullableString(patch.AIJobID),
		responseJSON,
		completedAt,
		tenantID,
		idempotencyKey,
		attemptCount,
	)
	record, err := scanAIRequest(row)
	if err != nil {
		return nil, resolveAIRequestWriteError(ctx, r, err, "complete ai request", tenantID, idempotencyKey)
	}
	return record, nil
}

func (r *postgresAIRequestRepo) FailAIRequest(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, patch domain.AIRequestFailure) (*domain.AIRequestRecord, error) {
	failedAt := patch.FailedAt
	if failedAt.IsZero() {
		failedAt = time.Now().UTC()
	}
	status := patch.Status
	if status == "" {
		status = domain.AIRequestStatusFailed
	}

	// Same terminal-status and claim-ownership fences as CompleteAIRequest: a
	// stale worker must not overwrite a newer claim, and must not consume a
	// newer worker's identity.
	query := `UPDATE ai_requests
		SET status = $1,
			error_message = $2,
			locked_until = NULL
		WHERE tenant_id = $3 AND idempotency_key = $4
			AND attempt_count = $5
			AND status NOT IN ('completed', 'skipped', 'non_deliverable')
		RETURNING ` + aiRequestColumns

	row := r.db.QueryRow(ctx, query,
		string(status),
		nullableString(patch.ErrorMessage),
		tenantID,
		idempotencyKey,
		attemptCount,
	)
	record, err := scanAIRequest(row)
	if err != nil {
		return nil, resolveAIRequestWriteError(ctx, r, err, "fail ai request", tenantID, idempotencyKey)
	}
	return record, nil
}

// ReleaseAIRequestClaim drops only the caller's own claim lock. The stable
// identity and its payload stay, so a retryable outcome can be delivered later
// instead of being consumed as done. The claim-ownership fence matters most
// here: clearing a live lock would let a third worker acquire a second
// concurrent active claim while the current holder is still in flight.
func (r *postgresAIRequestRepo) ReleaseAIRequestClaim(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, releasedAt time.Time) (*domain.AIRequestRecord, error) {
	if releasedAt.IsZero() {
		releasedAt = time.Now().UTC()
	}

	query := `UPDATE ai_requests
		SET locked_until = NULL,
			updated_at = $4
		WHERE tenant_id = $1 AND idempotency_key = $2
			AND attempt_count = $3
			AND status = 'processing'
		RETURNING ` + aiRequestColumns

	row := r.db.QueryRow(ctx, query, tenantID, idempotencyKey, attemptCount, releasedAt)
	record, err := scanAIRequest(row)
	if err != nil {
		return nil, resolveAIRequestWriteError(ctx, r, err, "release ai request claim", tenantID, idempotencyKey)
	}
	return record, nil
}

// resolveAIRequestWriteError tells a missing row apart from a row that exists
// but is already terminal. Without this, a stale worker would be told the
// record is missing and could not distinguish "someone else won" from "the
// identity was never created".
func resolveAIRequestWriteError(
	ctx context.Context,
	r *postgresAIRequestRepo,
	cause error,
	action string,
	tenantID string,
	idempotencyKey string,
) error {
	if !errors.Is(cause, pgx.ErrNoRows) {
		return fmt.Errorf("%s: %w", action, cause)
	}
	existing, err := r.getAIRequest(ctx, tenantID, idempotencyKey)
	if err != nil {
		return fmt.Errorf("%s: %w", action, cause)
	}
	if existing == nil {
		return domain.ErrAIRequestNotFound
	}
	return fmt.Errorf("%s: %w (current status %s)", action, domain.ErrAIRequestStaleClaim, existing.Status)
}

func (r *postgresAIRequestRepo) getAIRequest(ctx context.Context, tenantID, idempotencyKey string) (*domain.AIRequestRecord, error) {
	query := `SELECT ` + aiRequestColumns + `
		FROM ai_requests
		WHERE tenant_id = $1 AND idempotency_key = $2`
	record, err := scanAIRequest(r.db.QueryRow(ctx, query, tenantID, idempotencyKey))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return record, nil
}

type aiRequestTx interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func insertAIRequest(ctx context.Context, tx aiRequestTx, record *domain.AIRequestRecord, lockUntil time.Time) (*domain.AIRequestRecord, error) {
	requestJSON, err := marshalJSON(record.RequestPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal ai request payload: %w", err)
	}

	query := `INSERT INTO ai_requests (
			id, tenant_id, stream_id, request_id, idempotency_key,
			ai_session_id, ai_job_id, source_event_id, event_type,
			status, payload_hash, request_payload, error_message,
			attempt_count, locked_until, completed_at, created_at, updated_at
		) VALUES (
			COALESCE(NULLIF($1, '')::uuid, gen_random_uuid()), $2, $3, $4, $5,
			$6, $7, $8, $9,
			$10, $11, $12, $13,
			$14, $15, $16, $17, $18
		)
		ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
		RETURNING ` + aiRequestColumns

	row := tx.QueryRow(ctx, query,
		record.ID,
		record.TenantID,
		nullableString(record.StreamID),
		record.RequestID,
		record.IdempotencyKey,
		nullableString(record.AISessionID),
		nullableString(record.AIJobID),
		nullableString(record.SourceEventID),
		nullableString(record.EventType),
		string(record.Status),
		record.PayloadHash,
		requestJSON,
		nullableString(record.ErrorMessage),
		record.AttemptCount,
		lockUntil,
		record.CompletedAt,
		record.CreatedAt,
		record.UpdatedAt,
	)
	inserted, err := scanAIRequest(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, pgx.ErrNoRows
		}
		return nil, fmt.Errorf("insert ai request: %w", err)
	}
	return inserted, nil
}

func selectAIRequestForUpdate(ctx context.Context, tx aiRequestTx, tenantID, idempotencyKey string) (*domain.AIRequestRecord, error) {
	query := `SELECT ` + aiRequestColumns + `
		FROM ai_requests
		WHERE tenant_id = $1 AND idempotency_key = $2
		FOR UPDATE`
	row := tx.QueryRow(ctx, query, tenantID, idempotencyKey)
	record, err := scanAIRequest(row)
	if err != nil {
		return nil, fmt.Errorf("select ai request for update: %w", err)
	}
	return record, nil
}

func reclaimAIRequest(ctx context.Context, tx aiRequestTx, record *domain.AIRequestRecord, lockUntil time.Time) (*domain.AIRequestRecord, error) {
	requestJSON, err := marshalJSON(record.RequestPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal ai request payload: %w", err)
	}

	query := `UPDATE ai_requests
		SET request_id = $1,
			stream_id = $2,
			ai_session_id = $3,
			source_event_id = $4,
			event_type = $5,
			status = $6,
			request_payload = $7,
			error_message = NULL,
			locked_until = $8,
			attempt_count = attempt_count + 1
		WHERE tenant_id = $9 AND idempotency_key = $10
		RETURNING ` + aiRequestColumns

	row := tx.QueryRow(ctx, query,
		record.RequestID,
		nullableString(record.StreamID),
		nullableString(record.AISessionID),
		nullableString(record.SourceEventID),
		nullableString(record.EventType),
		string(domain.AIRequestStatusProcessing),
		requestJSON,
		lockUntil,
		record.TenantID,
		record.IdempotencyKey,
	)
	claimed, err := scanAIRequest(row)
	if err != nil {
		return nil, fmt.Errorf("reclaim ai request: %w", err)
	}
	return claimed, nil
}

func scanAIRequest(row scanner) (*domain.AIRequestRecord, error) {
	record := &domain.AIRequestRecord{}
	var (
		streamID, aiSessionID, aiJobID, sourceEventID, eventType, errorMessage *string
		requestJSON, responseJSON                                              []byte
		status                                                                 string
	)

	err := row.Scan(
		&record.ID,
		&record.TenantID,
		&streamID,
		&record.RequestID,
		&record.IdempotencyKey,
		&aiSessionID,
		&aiJobID,
		&sourceEventID,
		&eventType,
		&status,
		&record.PayloadHash,
		&requestJSON,
		&responseJSON,
		&errorMessage,
		&record.AttemptCount,
		&record.LockedUntil,
		&record.CompletedAt,
		&record.CreatedAt,
		&record.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	record.Status = domain.AIRequestStatus(status)
	setNullableString(&record.StreamID, streamID)
	setNullableString(&record.AISessionID, aiSessionID)
	setNullableString(&record.AIJobID, aiJobID)
	setNullableString(&record.SourceEventID, sourceEventID)
	setNullableString(&record.EventType, eventType)
	setNullableString(&record.ErrorMessage, errorMessage)
	if requestJSON != nil {
		if err := unmarshalJSON(requestJSON, &record.RequestPayload); err != nil {
			return nil, fmt.Errorf("unmarshal ai request payload: %w", err)
		}
	}
	if responseJSON != nil {
		if err := unmarshalJSON(responseJSON, &record.ResponsePayload); err != nil {
			return nil, fmt.Errorf("unmarshal ai request response payload: %w", err)
		}
	}
	return record, nil
}
