package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresAIRuntimeControlRepository) LeaseDueTTSVoiceProfileOperations(
	ctx context.Context,
	workerID string,
	now, leaseUntil time.Time,
	limit int,
) ([]*domain.TTSVoiceProfileOperation, error) {
	if limit < 1 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}
	rows, err := r.db.Query(ctx, `
		WITH candidates AS (
			SELECT operation.id
			FROM ai_tts_voice_profile_operations operation
			JOIN ai_tts_voice_profiles profile
			  ON profile.tenant_id = operation.tenant_id
			 AND profile.id = operation.profile_id
			WHERE operation.state IN ('pending', 'retry_wait')
			  AND operation.next_attempt_at <= $2
			  AND profile.status = 'provisioning'
			  AND (profile.profile_kind = 'preset' OR operation.provider_profile_id IS NOT NULL)
			ORDER BY operation.next_attempt_at, operation.created_at
			FOR UPDATE OF operation SKIP LOCKED
			LIMIT $4
		), leased AS (
			UPDATE ai_tts_voice_profile_operations operation
			SET state = 'leased',
			    attempt_count = operation.attempt_count + 1,
			    lease_owner = $1,
			    lease_token = gen_random_uuid(),
			    lease_expires_at = $3,
			    last_attempt_at = $2,
			    last_error_code = NULL
			FROM candidates
			WHERE operation.id = candidates.id
			RETURNING operation.*
		)
		SELECT `+prefixedTTSVoiceOperationColumns("leased")+`,
		       profile.profile_kind, profile.display_name, profile.style
		FROM leased
		JOIN ai_tts_voice_profiles profile
		  ON profile.tenant_id = leased.tenant_id
		 AND profile.id = leased.profile_id
		ORDER BY leased.next_attempt_at, leased.created_at`,
		strings.TrimSpace(workerID), now.UTC(), leaseUntil.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	operations := make([]*domain.TTSVoiceProfileOperation, 0, limit)
	for rows.Next() {
		operation, err := scanTTSVoiceProfileOperationWithProfile(rows)
		if err != nil {
			return nil, err
		}
		operations = append(operations, operation)
	}
	return operations, rows.Err()
}

func (r *postgresAIRuntimeControlRepository) RecoverExpiredTTSVoiceProfileOperations(
	ctx context.Context,
	now time.Time,
) (int64, error) {
	// Preset seeding is idempotent in the current AI contract, so an expired
	// preset lease may be retried. A cloned lease is outcome-unknown and must be
	// held for an operator because the upstream create ID is random.
	preset, err := r.db.Exec(ctx, `
		UPDATE ai_tts_voice_profile_operations operation
		SET state = 'retry_wait',
		    next_attempt_at = $1,
		    lease_owner = NULL,
		    lease_token = NULL,
		    lease_expires_at = NULL,
		    last_error_code = 'lease_expired_preset_retry'
		FROM ai_tts_voice_profiles profile
		WHERE operation.tenant_id = profile.tenant_id
		  AND operation.profile_id = profile.id
		  AND operation.state = 'leased'
		  AND operation.lease_expires_at <= $1
		  AND profile.status = 'provisioning'
		  AND (profile.profile_kind = 'preset' OR operation.provider_profile_id IS NOT NULL)`, now.UTC())
	if err != nil {
		return 0, err
	}
	cloned, err := r.db.Exec(ctx, `
		UPDATE ai_tts_voice_profile_operations operation
		SET state = 'operator_review',
		    lease_owner = NULL,
		    lease_token = NULL,
		    lease_expires_at = NULL,
		    last_error_code = 'lease_expired_outcome_unknown'
		FROM ai_tts_voice_profiles profile
		WHERE operation.tenant_id = profile.tenant_id
		  AND operation.profile_id = profile.id
		  AND operation.state = 'leased'
		  AND operation.lease_expires_at <= $1
		  AND profile.status = 'provisioning'
		  AND profile.profile_kind = 'cloned'
		  AND operation.provider_profile_id IS NULL`, now.UTC())
	if err != nil {
		return preset.RowsAffected(), err
	}
	return preset.RowsAffected() + cloned.RowsAffected(), nil
}

func (r *postgresAIRuntimeControlRepository) CompleteTTSVoiceProfileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	providerProfileID string,
	completedAt time.Time,
) (*domain.TTSVoiceProfile, error) {
	if operation == nil {
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	profile, err := scanTTSVoiceProfile(tx.QueryRow(ctx, `
		UPDATE ai_tts_voice_profiles profile
		SET provider_profile_id = $4, status = 'active'
		WHERE profile.tenant_id = $1
		  AND profile.id = $2
		  AND profile.status = 'provisioning'
		  AND EXISTS (
		      SELECT 1 FROM ai_tts_voice_profile_operations operation
		      WHERE operation.id = $3
		        AND operation.tenant_id = profile.tenant_id
		        AND operation.profile_id = profile.id
		        AND operation.state = 'leased'
		        AND operation.lease_token = $5
		  )
		RETURNING `+ttsVoiceProfileColumns,
		operation.TenantID, operation.ProfileID, operation.ID,
		strings.TrimSpace(providerProfileID), operation.LeaseToken,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	if err != nil {
		return nil, err
	}
	command, err := tx.Exec(ctx, `
		UPDATE ai_tts_voice_profile_operations
		SET state = 'completed',
		    provider_profile_id = $3,
		    lease_owner = NULL,
		    lease_token = NULL,
		    lease_expires_at = NULL,
		    last_error_code = NULL,
		    completed_at = $4
		WHERE id = $1 AND lease_token = $2`,
		operation.ID, operation.LeaseToken, strings.TrimSpace(providerProfileID), completedAt.UTC())
	if err != nil || command.RowsAffected() != 1 {
		if err != nil {
			return nil, err
		}
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return profile, nil
}

func (r *postgresAIRuntimeControlRepository) FailTTSVoiceProfileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	errorCode string,
	failedAt time.Time,
) error {
	return r.finishTTSVoiceProfileOperation(ctx, operation, domain.TTSVoiceOperationStateFailed, "", errorCode, time.Time{}, failedAt)
}

func (r *postgresAIRuntimeControlRepository) RetryTTSVoiceProfileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	providerProfileID, errorCode string,
	nextAttemptAt time.Time,
) error {
	return r.finishTTSVoiceProfileOperation(ctx, operation, domain.TTSVoiceOperationStateRetryWait, providerProfileID, errorCode, nextAttemptAt, time.Now().UTC())
}

func (r *postgresAIRuntimeControlRepository) ReviewTTSVoiceProfileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	providerProfileID, errorCode string,
	reviewedAt time.Time,
) error {
	return r.finishTTSVoiceProfileOperation(ctx, operation, domain.TTSVoiceOperationStateOperatorReview, providerProfileID, errorCode, time.Time{}, reviewedAt)
}

func (r *postgresAIRuntimeControlRepository) finishTTSVoiceProfileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	state, providerProfileID, errorCode string,
	nextAttemptAt, at time.Time,
) error {
	if operation == nil {
		return domain.ErrTTSVoiceOperationLeaseLost
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var nextAttempt any
	if !nextAttemptAt.IsZero() {
		nextAttempt = nextAttemptAt.UTC()
	}
	command, err := tx.Exec(ctx, `
		UPDATE ai_tts_voice_profile_operations
		SET state = $3,
		    provider_profile_id = NULLIF($4, ''),
		    next_attempt_at = COALESCE($5, next_attempt_at),
		    lease_owner = NULL,
		    lease_token = NULL,
		    lease_expires_at = NULL,
		    last_error_code = $6
		WHERE id = $1 AND lease_token = $2 AND state = 'leased'`,
		operation.ID,
		operation.LeaseToken,
		state,
		strings.TrimSpace(providerProfileID),
		nextAttempt,
		safeTTSVoiceOperationErrorCode(errorCode),
	)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return domain.ErrTTSVoiceOperationLeaseLost
	}
	if state == domain.TTSVoiceOperationStateFailed {
		command, err = tx.Exec(ctx, `
			UPDATE ai_tts_voice_profiles
			SET status = 'failed'
			WHERE tenant_id = $1 AND id = $2 AND status = 'provisioning'`,
			operation.TenantID, operation.ProfileID)
		if err != nil {
			return err
		}
		if command.RowsAffected() != 1 {
			return domain.ErrTTSVoiceOperationLeaseLost
		}
	}
	_ = at // updated_at is maintained by the table trigger.
	return tx.Commit(ctx)
}

func (r *postgresAIRuntimeControlRepository) TTSVoiceProfileReconciliationCounts(
	ctx context.Context,
) (domain.TTSVoiceReconciliationCounts, error) {
	var counts domain.TTSVoiceReconciliationCounts
	err := r.db.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE state = 'pending'),
		       COUNT(*) FILTER (WHERE state = 'leased'),
		       COUNT(*) FILTER (WHERE state = 'retry_wait'),
		       COUNT(*) FILTER (WHERE state = 'operator_review'),
		       COUNT(*) FILTER (WHERE state = 'completed'),
		       COUNT(*) FILTER (WHERE state = 'failed')
		FROM ai_tts_voice_profile_operations`).Scan(
		&counts.Pending, &counts.Leased, &counts.RetryWait,
		&counts.OperatorReview, &counts.Completed, &counts.Failed,
	)
	return counts, err
}

func (r *postgresAIRuntimeControlRepository) CompleteTTSVoiceProfile(
	ctx context.Context,
	tenantID, profileID, providerProfileID string,
) (*domain.TTSVoiceProfile, error) {
	profile, err := scanTTSVoiceProfile(r.db.QueryRow(ctx, `
		UPDATE ai_tts_voice_profiles
		SET provider_profile_id = $3,
		    status = 'active'
		WHERE tenant_id = $1
		  AND id = $2
		  AND status = 'provisioning'
		RETURNING `+ttsVoiceProfileColumns,
		tenantID,
		profileID,
		providerProfileID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTTSVoiceProfileNotFound
	}
	return profile, err
}

func (r *postgresAIRuntimeControlRepository) FailTTSVoiceProfile(
	ctx context.Context,
	tenantID, profileID string,
) error {
	_, err := r.db.Exec(ctx, `
		UPDATE ai_tts_voice_profiles
		SET status = 'failed'
		WHERE tenant_id = $1
		  AND id = $2
		  AND status = 'provisioning'`, tenantID, profileID)
	return err
}
