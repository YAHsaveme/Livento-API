package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"time"
)

const ttsVoiceProfileColumns = `
	id,
	tenant_id,
	provider,
	provider_profile_id,
	profile_kind,
	display_name,
	style,
	status,
	idempotency_key,
	request_hash,
	created_by,
	deleted_at,
	created_at,
	updated_at`

const ttsVoiceProfileOperationColumns = `
	id,
	tenant_id,
	profile_id,
	state,
	provider_request_key,
	provider_profile_id,
	attempt_count,
	next_attempt_at,
	lease_owner,
	lease_token,
	lease_expires_at,
	last_error_code,
	last_attempt_at,
	completed_at,
	created_at,
	updated_at`

func (r *postgresAIRuntimeControlRepository) ClaimTTSVoiceProfile(
	ctx context.Context,
	profile *domain.TTSVoiceProfile,
) (*domain.TTSVoiceProfileClaim, error) {
	if profile == nil {
		return nil, errors.New("TTS voice profile is required")
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// Serialize slot allocation per tenant. This prevents concurrent uploads
	// from both observing the same remaining custom_voice_slots quota.
	var lockedTenantID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM tenants WHERE id = $1 FOR UPDATE`, profile.TenantID).Scan(&lockedTenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrTTSVoiceProfileNotFound
		}
		return nil, err
	}

	existing, err := scanTTSVoiceProfile(tx.QueryRow(ctx, `
		SELECT `+ttsVoiceProfileColumns+`
		FROM ai_tts_voice_profiles
		WHERE tenant_id = $1 AND idempotency_key = $2`,
		profile.TenantID,
		profile.IdempotencyKey,
	))
	if err == nil {
		claim := &domain.TTSVoiceProfileClaim{Profile: existing}
		operation, operationErr := scanTTSVoiceProfileOperation(tx.QueryRow(ctx, `
			SELECT `+ttsVoiceProfileOperationColumns+`
			FROM ai_tts_voice_profile_operations
			WHERE tenant_id = $1 AND profile_id = $2 AND operation_type = 'create_profile'`,
			existing.TenantID,
			existing.ID,
		))
		if operationErr == nil {
			operation.ProfileKind = existing.ProfileKind
			operation.DisplayName = existing.DisplayName
			operation.Style = existing.Style
			claim.Operation = operation
		} else if !errors.Is(operationErr, pgx.ErrNoRows) {
			return nil, operationErr
		}
		switch {
		case existing.RequestHash != profile.RequestHash:
			claim.Conflict = true
		case existing.Status == domain.TTSVoiceProfileStatusActive:
			claim.Duplicate = true
		case existing.Status == domain.TTSVoiceProfileStatusProvisioning && operation != nil &&
			operation.State == domain.TTSVoiceOperationStatePending:
			// A pending operation has never crossed the lease-before-send
			// boundary, so an identical request may safely resume it.
			claim.Acquired = true
		case existing.Status == domain.TTSVoiceProfileStatusProvisioning:
			claim.Pending = true
		default:
			claim.Conflict = true
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return claim, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if profile.ProfileKind == domain.TTSVoiceProfileKindPreset {
		logicalPreset, logicalErr := scanTTSVoiceProfile(tx.QueryRow(ctx, `
			SELECT `+ttsVoiceProfileColumns+`
			FROM ai_tts_voice_profiles
			WHERE tenant_id = $1
			  AND provider = $2
			  AND profile_kind = 'preset'
			  AND display_name = $3
			  AND status IN ('provisioning', 'active')
			  AND deleted_at IS NULL
			ORDER BY created_at
			LIMIT 1`, profile.TenantID, profile.Provider, profile.DisplayName))
		if logicalErr == nil {
			claim := &domain.TTSVoiceProfileClaim{Profile: logicalPreset}
			switch {
			case logicalPreset.Style != profile.Style:
				claim.Conflict = true
			case logicalPreset.Status == domain.TTSVoiceProfileStatusActive:
				claim.Duplicate = true
			default:
				claim.Pending = true
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return claim, nil
		}
		if !errors.Is(logicalErr, pgx.ErrNoRows) {
			return nil, logicalErr
		}
	}

	var slotLimit int64
	err = tx.QueryRow(ctx, `
		WITH active_subscription AS (
			SELECT cs.entitlements_snapshot AS entitlements
			FROM customer_subscriptions cs
			WHERE cs.tenant_id = $1
			  AND cs.status = 'active'
			  AND cs.current_period_start IS NOT NULL
			  AND cs.current_period_end > CURRENT_TIMESTAMP
			LIMIT 1
		), effective_plan AS (
			SELECT entitlements FROM active_subscription
			UNION ALL
			SELECT sp.entitlements
			FROM service_plans sp
			WHERE sp.code = 'free'
			  AND sp.is_active = TRUE
			  AND NOT EXISTS (SELECT 1 FROM active_subscription)
			LIMIT 1
		)
		SELECT COALESCE(NULLIF(entitlements ->> 'custom_voice_slots', '')::bigint, 0)
		FROM effective_plan`, profile.TenantID).Scan(&slotLimit)
	if errors.Is(err, pgx.ErrNoRows) {
		slotLimit = 0
	} else if err != nil {
		return nil, err
	}

	var allocated int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM ai_tts_voice_profiles
		WHERE tenant_id = $1
		  AND status IN ('provisioning', 'active')
		  AND deleted_at IS NULL`, profile.TenantID).Scan(&allocated); err != nil {
		return nil, err
	}
	if slotLimit <= 0 || allocated >= slotLimit {
		return nil, domain.ErrTTSVoiceProfileQuota
	}

	created, err := scanTTSVoiceProfile(tx.QueryRow(ctx, `
		INSERT INTO ai_tts_voice_profiles (
			tenant_id,
			provider,
			profile_kind,
			display_name,
			style,
			status,
			idempotency_key,
			request_hash,
			created_by
		)
		VALUES ($1, $2, $3, $4, $5, 'provisioning', $6, $7, $8)
		RETURNING `+ttsVoiceProfileColumns,
		profile.TenantID,
		profile.Provider,
		profile.ProfileKind,
		profile.DisplayName,
		profile.Style,
		profile.IdempotencyKey,
		profile.RequestHash,
		profile.CreatedBy,
	))
	if err != nil {
		return nil, err
	}
	operation, err := scanTTSVoiceProfileOperation(tx.QueryRow(ctx, `
		INSERT INTO ai_tts_voice_profile_operations (
			tenant_id, profile_id, state, provider_request_key, next_attempt_at
		)
		VALUES ($1, $2, 'pending', $3, CURRENT_TIMESTAMP)
		RETURNING `+ttsVoiceProfileOperationColumns,
		created.TenantID,
		created.ID,
		ttsVoiceProviderRequestKey(created),
	))
	if err != nil {
		return nil, err
	}
	operation.ProfileKind = created.ProfileKind
	operation.DisplayName = created.DisplayName
	operation.Style = created.Style
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &domain.TTSVoiceProfileClaim{Profile: created, Operation: operation, Acquired: true}, nil
}

func (r *postgresAIRuntimeControlRepository) LeaseTTSVoiceProfileOperation(
	ctx context.Context,
	tenantID, profileID, workerID string,
	now, leaseUntil time.Time,
) (*domain.TTSVoiceProfileOperation, error) {
	operation, err := scanTTSVoiceProfileOperation(r.db.QueryRow(ctx, `
		UPDATE ai_tts_voice_profile_operations
		SET state = 'leased',
		    attempt_count = attempt_count + 1,
		    lease_owner = $3,
		    lease_token = gen_random_uuid(),
		    lease_expires_at = $5,
		    last_attempt_at = $4,
		    last_error_code = NULL
		WHERE tenant_id = $1
		  AND profile_id = $2
		  AND operation_type = 'create_profile'
		  AND state IN ('pending', 'retry_wait')
		  AND next_attempt_at <= $4
		RETURNING `+ttsVoiceProfileOperationColumns,
		tenantID,
		profileID,
		strings.TrimSpace(workerID),
		now.UTC(),
		leaseUntil.UTC(),
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	return operation, err
}
