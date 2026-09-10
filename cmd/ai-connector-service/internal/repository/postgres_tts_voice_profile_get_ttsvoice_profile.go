package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresAIRuntimeControlRepository) GetTTSVoiceProfile(
	ctx context.Context,
	tenantID, profileID string,
) (*domain.TTSVoiceProfile, error) {
	profile, err := scanTTSVoiceProfile(r.db.QueryRow(ctx, `
		SELECT `+ttsVoiceProfileColumns+`
		FROM ai_tts_voice_profiles
		WHERE tenant_id = $1
		  AND id = $2
		  AND status = 'active'
		  AND deleted_at IS NULL`, tenantID, profileID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTTSVoiceProfileNotFound
	}
	return profile, err
}

func (r *postgresAIRuntimeControlRepository) ListTTSVoiceProfiles(
	ctx context.Context,
	tenantID string,
) ([]*domain.TTSVoiceProfile, error) {
	rows, err := r.db.Query(ctx, `
		SELECT `+ttsVoiceProfileColumns+`
		FROM ai_tts_voice_profiles
		WHERE tenant_id = $1
		  AND status = 'active'
		  AND deleted_at IS NULL
		ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	profiles := make([]*domain.TTSVoiceProfile, 0)
	for rows.Next() {
		profile, err := scanTTSVoiceProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	return profiles, rows.Err()
}

func (r *postgresAIRuntimeControlRepository) DeleteTTSVoiceProfile(
	ctx context.Context,
	tenantID, profileID string,
	deletedAt time.Time,
) error {
	command, err := r.db.Exec(ctx, `
		UPDATE ai_tts_voice_profiles
		SET status = 'deleted',
		    deleted_at = $3
		WHERE tenant_id = $1
		  AND id = $2
		  AND status = 'active'
		  AND deleted_at IS NULL`, tenantID, profileID, deletedAt)
	if err != nil {
		return err
	}
	if command.RowsAffected() == 0 {
		return domain.ErrTTSVoiceProfileNotFound
	}
	return nil
}

func scanTTSVoiceProfile(row rowScanner) (*domain.TTSVoiceProfile, error) {
	var (
		profile           domain.TTSVoiceProfile
		providerProfileID *string
	)
	if err := row.Scan(
		&profile.ID,
		&profile.TenantID,
		&profile.Provider,
		&providerProfileID,
		&profile.ProfileKind,
		&profile.DisplayName,
		&profile.Style,
		&profile.Status,
		&profile.IdempotencyKey,
		&profile.RequestHash,
		&profile.CreatedBy,
		&profile.DeletedAt,
		&profile.CreatedAt,
		&profile.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if providerProfileID != nil {
		profile.ProviderProfileID = *providerProfileID
	}
	return &profile, nil
}

func scanTTSVoiceProfileOperation(row rowScanner) (*domain.TTSVoiceProfileOperation, error) {
	return scanTTSVoiceProfileOperationRow(row, false)
}

func scanTTSVoiceProfileOperationWithProfile(row rowScanner) (*domain.TTSVoiceProfileOperation, error) {
	return scanTTSVoiceProfileOperationRow(row, true)
}

func scanTTSVoiceProfileOperationRow(row rowScanner, withProfile bool) (*domain.TTSVoiceProfileOperation, error) {
	var (
		operation         domain.TTSVoiceProfileOperation
		providerProfileID *string
		nextAttemptAt     *time.Time
		leaseOwner        *string
		leaseToken        *string
		leaseExpiresAt    *time.Time
		lastErrorCode     *string
		lastAttemptAt     *time.Time
		completedAt       *time.Time
	)
	dest := []any{
		&operation.ID,
		&operation.TenantID,
		&operation.ProfileID,
		&operation.State,
		&operation.ProviderRequestKey,
		&providerProfileID,
		&operation.AttemptCount,
		&nextAttemptAt,
		&leaseOwner,
		&leaseToken,
		&leaseExpiresAt,
		&lastErrorCode,
		&lastAttemptAt,
		&completedAt,
		&operation.CreatedAt,
		&operation.UpdatedAt,
	}
	if withProfile {
		dest = append(dest, &operation.ProfileKind, &operation.DisplayName, &operation.Style)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if providerProfileID != nil {
		operation.ProviderProfileID = *providerProfileID
	}
	if leaseOwner != nil {
		operation.LeaseOwner = *leaseOwner
	}
	if leaseToken != nil {
		operation.LeaseToken = *leaseToken
	}
	if lastErrorCode != nil {
		operation.LastErrorCode = *lastErrorCode
	}
	operation.NextAttemptAt = nextAttemptAt
	operation.LeaseExpiresAt = leaseExpiresAt
	operation.LastAttemptAt = lastAttemptAt
	operation.CompletedAt = completedAt
	return &operation, nil
}

func prefixedTTSVoiceOperationColumns(alias string) string {
	parts := strings.Split(ttsVoiceProfileOperationColumns, ",")
	for index, part := range parts {
		parts[index] = alias + "." + strings.TrimSpace(part)
	}
	return strings.Join(parts, ", ")
}

func ttsVoiceProviderRequestKey(profile *domain.TTSVoiceProfile) string {
	if profile == nil {
		return strings.Repeat("0", 64)
	}
	hash := sha256.Sum256([]byte("livento:tts:create:v1\x00" + profile.TenantID + "\x00" + profile.ID + "\x00" + profile.RequestHash))
	return hex.EncodeToString(hash[:])
}

func safeTTSVoiceOperationErrorCode(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "reconciliation_error"
	}
	var builder strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' || char == '.' || char == '-' {
			builder.WriteRune(char)
		}
		if builder.Len() == 64 {
			break
		}
	}
	if builder.Len() == 0 {
		return "reconciliation_error"
	}
	return builder.String()
}
